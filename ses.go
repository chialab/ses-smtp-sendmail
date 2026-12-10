package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"
)

// maxMessageBytes is the largest raw message SES accepts, MIME encoding included.
const maxMessageBytes = 40 << 20

// maxRecipients is the most recipients SES accepts for a single message.
const maxRecipients = 50

var (
	errNoRegion = errors.New("no AWS region configured (set AWS_REGION)")
	// errTemporary marks failures worth retrying later: throttling, SES or network outages.
	errTemporary = errors.New("temporary failure")
	// errPermanent marks failures that retrying won't fix: rejected message, unverified identity, ...
	errPermanent = errors.New("permanent failure")
)

// sender hands a raw message over for delivery and returns its message ID.
// from may be empty: SES then takes the sender from the From header.
type sender interface {
	Send(ctx context.Context, from string, to []string, msg []byte) (string, error)
}

// newSenderFunc builds the sender: newSESSender, or a fake in tests.
type newSenderFunc func(ctx context.Context, configurationSet string) (sender, error)

type sesSender struct {
	client           *sesv2.Client
	configurationSet string
}

// newSESSender loads the AWS configuration from the SDK default chain.
func newSESSender(ctx context.Context, configurationSet string) (sender, error) {
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading AWS configuration: %w", err)
	}

	if cfg.Region == "" {
		return nil, errNoRegion
	}

	return &sesSender{client: sesv2.NewFromConfig(cfg), configurationSet: configurationSet}, nil
}

func (s *sesSender) Send(ctx context.Context, from string, to []string, msg []byte) (string, error) {
	input := &sesv2.SendEmailInput{
		// Destination is the envelope: it keeps Bcc recipients, absent from the headers.
		Destination: &types.Destination{ToAddresses: to},
		Content:     &types.EmailContent{Raw: &types.RawMessage{Data: msg}},
	}

	if from != "" {
		input.FromEmailAddress = aws.String(from)
	}

	if s.configurationSet != "" {
		input.ConfigurationSetName = aws.String(s.configurationSet)
	}

	out, err := s.client.SendEmail(ctx, input)
	if err != nil {
		return "", classify(err)
	}

	return aws.ToString(out.MessageId), nil
}

// isTemporary reports client-side SES error codes that go away by themselves.
func isTemporary(code string) bool {
	switch code {
	case "TooManyRequestsException", "LimitExceededException", "ThrottlingException",
		"SendingPausedException": // sending resumes once the account or configuration set is re-enabled
		return true
	default:
		return false
	}
}

// classify wraps err with errTemporary or errPermanent.
func classify(err error) error {
	apiErr, ok := errors.AsType[smithy.APIError](err)
	if ok && apiErr.ErrorFault() == smithy.FaultClient && !isTemporary(apiErr.ErrorCode()) {
		return fmt.Errorf("%w: %w", errPermanent, err)
	}

	// Server and unknown faults, throttling, network errors, missing credentials, timeouts:
	// when in doubt, let the client retry rather than lose the message.
	return fmt.Errorf("%w: %w", errTemporary, err)
}
