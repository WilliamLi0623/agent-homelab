package k3s

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func unicodeReplyPairs(t *testing.T, normal, alias, a, b string, run func(*testing.T, string)) {
	t.Helper()
	for _, escaped := range []bool{false, true} {
		for _, reverse := range []bool{false, true} {
			name := "literal"
			quote := strconv.Quote
			if escaped {
				name = "escaped"
				quote = strconv.QuoteToASCII
			}
			first, second := quote(normal)+":"+a, quote(alias)+":"+b
			if reverse {
				name += "_reverse"
				first, second = second, first
			}
			t.Run(name, func(t *testing.T) { run(t, first+","+second) })
		}
	}
}

func TestUnicodeMessageReceiptKeepsExactIntentAcrossReopen(t *testing.T) {
	t.Parallel()
	unicodeReplyPairs(t, "events", "eventſ", "null", "[]", func(t *testing.T, fields string) {
		f := newProtocolFixture(t)
		posts := 0
		runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost {
				posts++
				return ambiguousReply(200, `{"thread_id":"thread",`+fields+`}`), nil
			}
			if strings.Contains(r.URL.Path, "/pods") {
				return ambiguousReply(200, podListBody(f)), nil
			}
			return ambiguousReply(200, f.jobBody(nil)), nil
		})
		first := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue")
		before := f.handle(t)
		f.reopen(t)
		second := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue")
		after := f.handle(t)
		if !errors.Is(first, store.ErrContinuationDeliveryUnknown) || second == nil || posts != 1 || !before.Unresolved() || before.OperationKind != store.ExecutionOperationMessage || after != before {
			t.Fatalf("message alias settled or changed intent: first=%v second=%v posts=%d before=%+v after=%+v", first, second, posts, before, after)
		}
	})
}

func TestUnicodeCancelReceiptKeepsExactIntentAcrossReopen(t *testing.T) {
	t.Parallel()
	unicodeReplyPairs(t, "status", "ſtatus", `"Failure"`, `"Success"`, func(t *testing.T, fields string) {
		f := newProtocolFixture(t)
		deletes := 0
		runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete {
				deletes++
				return ambiguousReply(200, `{"kind":"Status","apiVersion":"v1",`+fields+`,"details":{"name":"job","uid":"original-uid"}}`), nil
			}
			return ambiguousReply(200, f.jobBody(nil)), nil
		})
		first := New(runtime, f.db).Cancel(context.Background(), "job")
		before := f.handle(t)
		f.reopen(t)
		second := New(runtime, f.db).Cancel(context.Background(), "job")
		after := f.handle(t)
		if !errors.Is(first, ErrUnknown) || second == nil || deletes != 1 || !before.Unresolved() || before.OperationKind != store.ExecutionOperationCancel || after != before {
			t.Fatalf("cancel alias settled or changed intent: first=%v second=%v deletes=%d before=%+v after=%+v", first, second, deletes, before, after)
		}
	})
}

func TestUnicodeResultReceiptCannotCompleteAcrossReopen(t *testing.T) {
	t.Parallel()
	unicodeReplyPairs(t, "events", "eventſ", "null", "[]", func(t *testing.T, fields string) {
		f := newProtocolFixture(t)
		mutations := 0
		runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet {
				mutations++
			}
			if strings.HasSuffix(r.URL.Path, "/result") {
				return ambiguousReply(200, `{"thread_id":"thread",`+fields+`,"commit_sha":"0123456789abcdef0123456789abcdef01234567"}`), nil
			}
			if strings.Contains(r.URL.Path, "/pods") {
				return ambiguousReply(200, podListBody(f)), nil
			}
			return ambiguousReply(200, f.jobBody(nil)), nil
		})
		before := f.handle(t)
		_, first := New(runtime, f.db).CollectResult(context.Background(), "job")
		f.reopen(t)
		_, second := New(runtime, f.db).CollectResult(context.Background(), "job")
		after := f.handle(t)
		if !errors.Is(first, ErrResultProtocol) || !errors.Is(second, ErrResultProtocol) || mutations != 0 || before != after {
			t.Fatalf("result alias advanced execution: first=%v second=%v mutations=%d before=%+v after=%+v", first, second, mutations, before, after)
		}
	})
}
