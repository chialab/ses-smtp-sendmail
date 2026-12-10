package main

import (
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"
)

var errDial = errors.New("dial tcp: connection refused")

func TestClassify(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		want error
	}{
		"Rejected":      {&types.MessageRejected{Message: new("Email address is not verified.")}, errPermanent},
		"BadRequest":    {&types.BadRequestException{}, errPermanent},
		"MailFrom":      {&types.MailFromDomainNotVerifiedException{}, errPermanent},
		"Suspended":     {&types.AccountSuspendedException{}, errPermanent},
		"Throttled":     {&types.TooManyRequestsException{}, errTemporary},
		"Limit":         {&types.LimitExceededException{}, errTemporary},
		"Paused":        {&types.SendingPausedException{}, errTemporary},
		"ServerFault":   {&smithy.GenericAPIError{Code: "InternalFailure", Fault: smithy.FaultServer}, errTemporary},
		"UnknownFault":  {&smithy.GenericAPIError{Code: "Unexpected"}, errTemporary},
		"NotAnAPIError": {errDial, errTemporary},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := classify(tt.err)
			if !errors.Is(got, tt.want) || !errors.Is(got, tt.err) {
				t.Errorf("expected %v wrapping %v, got %v", tt.want, tt.err, got)
			}
		})
	}
}
