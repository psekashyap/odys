package localtls

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckHost(t *testing.T) {
	for _, h := range []string{"eval.odys.test", "a.test", "brain-1.odys.test", strings.Repeat("a", 63) + ".test"} {
		if err := CheckHost(h); err != nil {
			t.Errorf("%q refused: %v", h, err)
		}
	}
	for h, why := range map[string]string{
		"":                                 "empty",
		"Eval.odys.test":                   "lowercase",
		"eval.odys.test.":                  "trailing dot",
		"eval.odys.example":                "not under .test",
		"odys.localhost":                   "not under .test",
		"test":                             "not under",
		"127.0.0.1":                        "IP literal",
		"[::1]":                            "IP literal",
		"eval.odys.test:8443":              "IP literal", // a colon is never part of a name
		"eval_odys.test":                   "DNS label",
		"-eval.odys.test":                  "DNS label",
		"eval..test":                       "DNS label",
		strings.Repeat("a", 64) + ".test":  "DNS label",
		strings.Repeat("a.", 130) + "test": "253",
	} {
		err := CheckHost(h)
		if !errors.Is(err, ErrHost) || !strings.Contains(err.Error(), why) {
			t.Errorf("%q: %v, want ErrHost mentioning %q", h, err, why)
		}
	}
}
