package release_test

import (
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

func TestCredentialHost(t *testing.T) {
	ok := map[string]string{
		"https://brain.odys.example":     "brain.odys.example",
		"https://eval.odys.example:8443": "eval.odys.example",
		"https://192.0.2.10":             "192.0.2.10",
		"https://[2001:db8::1]:9443":     "2001:db8::1",
		"https://a-b.c-d.example":        "a-b.c-d.example",
	}
	for o, want := range ok {
		got, err := release.CredentialHost(o)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v (want %q)", o, got, err, want)
		}
	}
	for _, o := range []string{
		"http://brain.odys.example", "https://Brain.odys.example", "https://brain.odys.example.",
		"https://brain.odys.example:443", "https://brain.odys.example:0", "https://brain.odys.example:080",
		"https://brain.odys.example/", "https://brain.odys.example/path", "https://brain.odys.example?q",
		"https://brain.odys.example#f", "https://user@brain.odys.example", "https://localhost",
		"https://127.1", "https://2130706433", "https://0x7f.0.0.1", "https://[::ffff:127.0.0.1]",
		"https://[2001:DB8::1]", "https://[fe80::1%25eth0]", "https://[brain.odys.example]",
		"https://-brain.odys.example", "https://brain_odys.example", "brain.odys.example", "",
	} {
		if _, err := release.CredentialHost(o); err == nil {
			t.Errorf("%q accepted", o)
		}
	}
}

func TestOriginsShareNoCredentialHost(t *testing.T) {
	for _, o := range []release.Origins{
		{Brain: "https://odys.example", Evaluator: "https://odys.example:8443"},
		{Brain: "https://192.0.2.10:8740", Evaluator: "https://192.0.2.10:8741"},
	} {
		wantCode(t, o.Brain+" / "+o.Evaluator, o.Check(), release.CodeOrigin)
	}
	if err := (release.Origins{Brain: "https://brain.odys.example", Evaluator: "https://eval.odys.example"}).Check(); err != nil {
		t.Fatal(err)
	}
}
