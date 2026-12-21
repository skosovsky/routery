package routerykafka

import (
	"context"
	"errors"
	"testing"

	"github.com/segmentio/kafka-go"

	"github.com/skosovsky/routery"
)

func TestBatchAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		batch  kafka.WriteErrors
		states []MessageState
	}{
		{"mixed", kafka.WriteErrors{nil, kafka.RequestTimedOut, kafka.MessageSizeTooLarge}, []MessageState{Acknowledged, TransientFailure, PermanentFailure}},
		{"short", kafka.WriteErrors{kafka.RequestTimedOut}, []MessageState{Unknown, Unknown}},
		{"long", kafka.WriteErrors{nil, nil}, []MessageState{Unknown}},
		{"transient", kafka.WriteErrors{kafka.RequestTimedOut, kafka.RequestTimedOut}, []MessageState{TransientFailure, TransientFailure}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// Arrange.
			writer := &fakeWriter{err: tc.batch}
			retry := routery.RetryIf[PublishRequest, routery.BasicKind, routery.BasicReason, PublishResult](
				3,
				0,
				RetryPolicy[PublishRequest](nil),
			)
			req := PublishRequest{Messages: make([]kafka.Message, len(tc.states))}
			// Act.
			result, err := routery.InvokeRouteHandler(t.Context(), req, retry(NewProducerRouteHandler(writer)))
			// Assert.
			batch, ok := errors.AsType[kafka.WriteErrors](err)
			if !ok || len(batch) != len(tc.batch) || writer.calls.Load() != 1 || !result.HasPayload ||
				len(result.Payload.Messages) != len(tc.states) {
				t.Fatal(result, err, writer.calls.Load())
			}
			checkBatch(t, result.Payload.Messages, tc.states, batch, tc.batch)
		})
	}
}

func checkBatch(t *testing.T, facts []MessageResult, states []MessageState, batch, want kafka.WriteErrors) {
	t.Helper()
	for i, state := range states {
		fact := facts[i]
		if fact.Index != i || fact.State != state {
			t.Fatal(fact)
		}
		if state == Unknown {
			if _, ok := errors.AsType[kafka.WriteErrors](fact.Err); !ok {
				t.Fatal(fact)
			}
		} else if !errors.Is(fact.Err, want[i]) || !errors.Is(batch[i], want[i]) {
			t.Fatal(fact)
		}
	}
}

type cancelWriter struct {
	cancel   context.CancelFunc
	retained []kafka.Message
}

func (w *cancelWriter) WriteMessages(ctx context.Context, msgs ...kafka.Message) error {
	w.retained = msgs
	w.cancel()
	return ctx.Err()
}

func TestCanceledWriteCompletion(t *testing.T) {
	t.Parallel()
	// Arrange.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer := &cancelWriter{cancel: cancel}
	data := new(int)
	*data = 17
	msgs := []kafka.Message{
		{
			Key:        []byte("k"),
			Value:      []byte("v"),
			Headers:    []kafka.Header{{Key: "h", Value: []byte("b")}},
			WriterData: data,
		},
	}
	// Act.
	_, err := routery.InvokeRouteHandler(ctx, PublishRequest{Messages: msgs}, NewProducerRouteHandler(writer))
	msgs[0].Key[0] = 'X'
	msgs[0].Value[0] = 'X'
	msgs[0].Headers[0].Value[0] = 'X'
	msgs[0].Headers[0].Key = "changed"
	// Assert at simulated SDK completion, before releasing the host-owned data.
	if !errors.Is(err, context.Canceled) || len(writer.retained) != 1 {
		t.Fatal(err)
	}
	m := writer.retained[0]
	if string(m.Key) != "k" || string(m.Value) != "v" || m.Headers[0].Key != "h" || string(m.Headers[0].Value) != "b" ||
		m.WriterData != data ||
		*data != 17 {
		t.Fatal(m)
	}
}
