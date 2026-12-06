package campaign

import (
	"bytes"
	"errors"
	"testing"
)

// V2 FACTORY_AUTO_REMEDIATION scope: no_automatic_remediation is the
// controller's host/cluster rule (it inspects, never repairs) and stays
// mandatory; the selector config v2 has no factory_auto_remediation key at
// all, so a v2 config carrying one is refused wherever it is placed. The
// mode is accepted only in the Day 9 run configuration (d9live), which
// scopes it to the episode stage's application remediation.
func TestV2SelectorConfigRefusesFactoryAutoRemediation(t *testing.T) {
	base := loadBounded(t)
	read := func(name string) ([]byte, error) { return sealedV2FS(name) }
	if _, err := DecodeSealedConfigV2(base.Raw, boundedCampaign, read); err != nil {
		t.Fatalf("the sealed v2 config no longer decodes: %v", err)
	}
	for name, raw := range map[string][]byte{
		"host floors": bytes.Replace(base.Raw, []byte(`"no_automatic_remediation": true`),
			[]byte(`"no_automatic_remediation": true, "factory_auto_remediation": "true"`), 1),
		"top level": bytes.Replace(base.Raw, []byte(`"scenario"`), []byte(`"factory_auto_remediation": "true", "scenario"`), 1),
	} {
		if bytes.Equal(raw, base.Raw) {
			t.Fatalf("%s: mutation did not apply", name)
		}
		if _, err := DecodeSealedConfigV2(raw, boundedCampaign, read); !errors.Is(err, ErrInvalidSelectorConfigV2) {
			t.Fatalf("%s: factory_auto_remediation accepted in a v2 selector config: %v", name, err)
		}
	}
}
