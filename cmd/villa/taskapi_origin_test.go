package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestEveryTaskMutationCarriesTheSameOriginHeaders guards the dashboard's
// same-origin rule from the client side: a state-changing request without
// Content-Type application/json and a matching Origin is refused with 403
// (internal/dashboard/middleware.go). approve, deny and cancel carry no body,
// and they once went out without either header, so `villa task cancel` and
// `villa task deny` could never reach the runner.
func TestEveryTaskMutationCarriesTheSameOriginHeaders(t *testing.T) {
	type seen struct{ method, path, ctype, origin string }
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, seen{r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Origin")})
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	a := taskAPIDeps{base: srv.URL, client: srv.Client()}
	ctx := context.Background()

	for _, verb := range []string{"cancel", "deny"} {
		if err := a.answer(ctx, verb, "t1", nil); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
	}
	if err := a.answer(ctx, "approve", "t1", map[string]bool{"rest": true}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("requests = %d, want 3", len(got))
	}
	for _, s := range got {
		if s.ctype != "application/json" || s.origin != srv.URL {
			t.Errorf("%s %s went out with Content-Type %q and Origin %q; the dashboard refuses a mutation without application/json and Origin %q",
				s.method, s.path, s.ctype, s.origin, srv.URL)
		}
	}
}

// TestTaskAnswerPrintsTheVerbsPastTense guards the line the operator reads
// after approve, deny or cancel: it once appended "d" to the verb and printed
// "denyd" and "canceld".
func TestTaskAnswerPrintsTheVerbsPastTense(t *testing.T) {
	for verb, want := range map[string]string{"approve": "approved abc\n", "deny": "denied abc\n", "cancel": "cancelled abc\n"} {
		d, _ := newTaskFixture(t)
		cmd, out, errOut := lifecycleTestCmd()
		if code := runTaskAnswer(cmd, verb, "abc", false, d); code != exitPass {
			t.Fatalf("%s: exit %d, stderr=%q", verb, code, errOut.String())
		}
		if out.String() != want {
			t.Errorf("%s printed %q, want %q", verb, out.String(), want)
		}
	}
}
