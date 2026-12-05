package api_test

import (
	"net/http"
	"testing"

	"github.com/truvity/pdf/api"
	"github.com/truvity/pdf/errs"
	"github.com/truvity/pdf/storage"
)

func ctxHeader(v string) http.Header {
	h := http.Header{}
	if v != "" {
		h.Set(api.RequestContextHeader, v)
	}
	return h
}

func TestLWACaller(t *testing.T) {
	role := `{"identity":{"userArn":"arn:test:sts::ACCOUNT-A:assumed-role/Caller/session-1","caller":"AROAEXAMPLE:session-1"}}`
	role2 := `{"identity":{"userArn":"arn:test:sts::ACCOUNT-A:assumed-role/Caller/another-session"}}`
	other := `{"identity":{"userArn":"arn:test:sts::ACCOUNT-A:assumed-role/Other/session-1"}}`
	user := `{"identity":{"userArn":"arn:test:iam::ACCOUNT-A:user/someone"}}`
	callerOnly := `{"identity":{"caller":"AIDAEXAMPLE"}}`

	id := func(v string) string {
		got, err := api.LWACaller(ctxHeader(v))
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		return got
	}
	if id(role) != id(role2) {
		t.Error("two sessions of one role must be one caller")
	}
	if id(role) == id(other) || id(role) == id(user) || id(user) == id(callerOnly) {
		t.Error("different principals share a caller")
	}
	if id(role) == storage.CallerID("local") {
		t.Error("a principal collided with the local caller")
	}
	for _, bad := range []string{"", "not json", `{}`, `{"identity":{}}`} {
		if _, err := api.LWACaller(ctxHeader(bad)); errs.CodeOf(err) != errs.Forbidden {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestLocalCallerIsFixed(t *testing.T) {
	a, _ := api.LocalCaller(http.Header{})
	b, _ := api.LocalCaller(ctxHeader(`{"identity":{"userArn":"forged"}}`))
	if a != b {
		t.Fatal("a local server must ignore the request-context header: any client can forge it")
	}
}
