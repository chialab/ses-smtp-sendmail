//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sestypes "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// Integration tests run against AWS Emulator (https://docs.aws.amazon.com/emulator/latest/userguide/),
// never against real AWS: see CONTRIBUTING.md. SES publishes a Send event for every message to
// SNS, which delivers it to SQS: that's how the tests see what SES actually got.

const (
	emulatorAccount = "000000000000"
	simulatorTo     = "success@simulator.amazonses.com"
	eventTimeout    = time.Minute
	testIDHeader    = "X-Ses-Smtp-Sendmail-Test"
)

type sesEvent struct {
	EventType string `json:"eventType"`
	Mail      struct {
		Source      string   `json:"source"`
		Destination []string `json:"destination"`
		Headers     []struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		} `json:"headers"`
	} `json:"mail"`
}

func (e *sesEvent) header(name string) (string, bool) {
	for _, h := range e.Mail.Headers {
		if strings.EqualFold(h.Name, name) {
			return h.Value, true
		}
	}

	return "", false
}

type emulator struct {
	ses              *sesv2.Client
	sqs              *sqs.Client
	queueURL         string
	configurationSet string
	sender           string // verified
	bcc              string // verified, as the SES sandbox requires for recipients
	events           map[string]*sesEvent
}

//nolint:paralleltest // the subtests share one queue and its event map, and the AWS_* environment
func TestIntegration(t *testing.T) {
	if os.Getenv("AWS_ENDPOINT_URL") == "" {
		t.Skip("AWS_ENDPOINT_URL is not set: run against AWS Emulator, see CONTRIBUTING.md")
	}

	emu := setupEmulator(t)

	t.Run("SMTP", func(t *testing.T) {
		snd, err := newSESSender(t.Context(), emu.configurationSet)
		if err != nil {
			t.Fatal(err)
		}

		addr := startSMTP(t, &smtpConfig{allowUnauthenticated: true}, snd)
		client := dialSMTP(t, addr, nil)

		err = client.SendMail(emu.sender, []string{simulatorTo, emu.bcc}, strings.NewReader(emu.message(t, "smtp")))
		if err != nil {
			t.Fatal(err)
		}

		emu.checkSent(t, "smtp")
	})

	t.Run("Sendmail", func(t *testing.T) {
		var stdout, stderr bytes.Buffer

		code := run(t.Context(), []string{"sendmail", "-t", "-i", "--configuration-set", emu.configurationSet},
			strings.NewReader(emu.message(t, "sendmail")), &stdout, &stderr, os.Getenv, newSESSender)
		if code != 0 {
			t.Fatalf("expected exit code 0, got %d: %s", code, stderr.String())
		}

		emu.checkSent(t, "sendmail")
	})

	t.Run("UnverifiedSender", func(t *testing.T) {
		var stdout, stderr bytes.Buffer

		msg := strings.Replace(emu.message(t, "unverified"), emu.sender, "unverified-"+emu.sender, 1)

		code := run(t.Context(), []string{"sendmail", "-t"}, strings.NewReader(msg), &stdout, &stderr,
			os.Getenv, newSESSender)
		if code != exUnavailable || !strings.Contains(stderr.String(), "MessageRejected") {
			t.Fatalf("expected exit code %d and MessageRejected, got %d: %s", exUnavailable, code, stderr.String())
		}
	})
}

func (e *emulator) message(t *testing.T, id string) string {
	t.Helper()

	return fmt.Sprintf("From: %s\nTo: %s\nBcc: %s\nSubject: %s\n%s: %s\n\nHello from %s.\n",
		e.sender, simulatorTo, e.bcc, t.Name(), testIDHeader, id, t.Name())
}

// checkSent waits for the Send event of the message tagged id and checks what SES got.
func (e *emulator) checkSent(t *testing.T, id string) {
	t.Helper()

	event := e.waitEvent(t, id)

	if !slices.Contains(event.Mail.Destination, simulatorTo) || !slices.Contains(event.Mail.Destination, e.bcc) {
		t.Errorf("expected recipients %q and %q, got %q", simulatorTo, e.bcc, event.Mail.Destination)
	}

	if event.Mail.Source != e.sender {
		t.Errorf("expected source %q, got %q", e.sender, event.Mail.Source)
	}

	_, ok := event.header("Bcc")
	if ok {
		t.Error("the Bcc header reached SES")
	}
}

func (e *emulator) waitEvent(t *testing.T, tag string) *sesEvent {
	t.Helper()

	deadline := time.Now().Add(eventTimeout)

	for e.events[tag] == nil && time.Now().Before(deadline) {
		out, err := e.sqs.ReceiveMessage(t.Context(), &sqs.ReceiveMessageInput{
			QueueUrl: &e.queueURL, MaxNumberOfMessages: 10, WaitTimeSeconds: 5,
		})
		if err != nil {
			t.Fatal(err)
		}

		for _, received := range out.Messages {
			_, err = e.sqs.DeleteMessage(t.Context(), &sqs.DeleteMessageInput{
				QueueUrl: &e.queueURL, ReceiptHandle: received.ReceiptHandle,
			})
			if err != nil {
				t.Fatal(err)
			}

			var event sesEvent

			err = json.Unmarshal([]byte(aws.ToString(received.Body)), &event)
			if err != nil || event.EventType != "Send" {
				continue
			}

			eventTag, ok := event.header(testIDHeader)
			if ok {
				e.events[eventTag] = &event
			}
		}
	}

	if e.events[tag] == nil {
		t.Fatalf("no Send event for %q within %s", tag, eventTimeout)
	}

	return e.events[tag]
}

// setupEmulator checks it talks to the emulator, then creates identities, an SNS topic,
// an SQS queue and a configuration set publishing Send events to them.
func setupEmulator(t *testing.T) *emulator {
	t.Helper()

	ctx := t.Context()

	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}

	identity, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatal(err)
	}

	if aws.ToString(identity.Account) != emulatorAccount {
		t.Fatalf("refusing to run against account %s: not AWS Emulator", aws.ToString(identity.Account))
	}

	name := "ses-smtp-sendmail-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	emu := &emulator{
		ses:              sesv2.NewFromConfig(cfg),
		sqs:              sqs.NewFromConfig(cfg),
		configurationSet: name,
		sender:           name + "@example.com",
		bcc:              "bcc-" + name + "@example.com",
		events:           map[string]*sesEvent{},
	}

	for _, address := range []string{emu.sender, emu.bcc} {
		_, err = emu.ses.CreateEmailIdentity(ctx, &sesv2.CreateEmailIdentityInput{EmailIdentity: &address})
		if err != nil {
			t.Fatal(err)
		}

		emu.waitVerified(t, address)
	}

	topicARN := emu.subscribeQueue(t, sns.NewFromConfig(cfg), name)

	_, err = emu.ses.CreateConfigurationSet(ctx, &sesv2.CreateConfigurationSetInput{ConfigurationSetName: &name})
	if err != nil {
		t.Fatal(err)
	}

	_, err = emu.ses.CreateConfigurationSetEventDestination(ctx, &sesv2.CreateConfigurationSetEventDestinationInput{
		ConfigurationSetName: &name,
		EventDestinationName: &name,
		EventDestination: &sestypes.EventDestinationDefinition{
			Enabled:            true,
			MatchingEventTypes: []sestypes.EventType{sestypes.EventTypeSend},
			SnsDestination:     &sestypes.SnsDestination{TopicArn: topicARN},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The emulator drops all state when it stops: no cleanup needed.
	return emu
}

// subscribeQueue creates an SNS topic and an SQS queue named name, subscribes the queue to the
// topic with raw delivery, and returns the topic ARN.
func (e *emulator) subscribeQueue(t *testing.T, snsClient *sns.Client, name string) *string {
	t.Helper()

	ctx := t.Context()

	topic, err := snsClient.CreateTopic(ctx, &sns.CreateTopicInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}

	queue, err := e.sqs.CreateQueue(ctx, &sqs.CreateQueueInput{QueueName: &name})
	if err != nil {
		t.Fatal(err)
	}

	e.queueURL = aws.ToString(queue.QueueUrl)

	attrs, err := e.sqs.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: &e.queueURL, AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	if err != nil {
		t.Fatal(err)
	}

	queueARN := attrs.Attributes[string(sqstypes.QueueAttributeNameQueueArn)]
	policy := fmt.Sprintf(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow",`+
		`"Principal":{"Service":"sns.amazonaws.com"},"Action":"sqs:SendMessage","Resource":%q,`+
		`"Condition":{"ArnEquals":{"aws:SourceArn":%q}}}]}`, queueARN, aws.ToString(topic.TopicArn))

	_, err = e.sqs.SetQueueAttributes(ctx, &sqs.SetQueueAttributesInput{
		QueueUrl: &e.queueURL, Attributes: map[string]string{"Policy": policy},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = snsClient.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn: topic.TopicArn, Protocol: aws.String("sqs"), Endpoint: &queueARN,
		Attributes: map[string]string{"RawMessageDelivery": "true"},
	})
	if err != nil {
		t.Fatal(err)
	}

	return topic.TopicArn
}

var errNotVerified = errors.New("identity not verified")

func (e *emulator) waitVerified(t *testing.T, address string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), eventTimeout)
	defer cancel()

	for {
		out, err := e.ses.GetEmailIdentity(ctx, &sesv2.GetEmailIdentityInput{EmailIdentity: &address})
		if err != nil {
			t.Fatalf("%s: %v", address, errors.Join(errNotVerified, err))
		}

		if out.VerifiedForSendingStatus {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("%s: %v", address, errNotVerified)
		case <-time.After(time.Second):
		}
	}
}
