package worldgen

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
)

const (
	providerStatusDefined   = "defined"
	providerStatusQualified = "qualified"
	providerStatusDisabled  = "disabled"

	qualificationPending = "pending"
	qualificationGreen   = "green"
)

type providerQualificationRecord struct {
	Capabilities          []string          `json:"capabilities"`
	PhysicalProvider      string            `json:"physical_provider,omitempty"`
	Qualification         map[string]string `json:"qualification"`
	RequiredQualification []string          `json:"required_qualification"`
	Status                string            `json:"status"`
}

type providerPolicyDocument struct {
	AllowedProviders      map[string][]string                    `json:"allowed_providers"`
	CatalogueVersion      string                                 `json:"catalogue_version"`
	QualificationSnapshot map[string]providerQualificationRecord `json:"qualification_snapshot"`
}

//go:embed provider_policy_v2_2_day4b.json
var providerPolicyV22Day4B []byte

var (
	currentProviderPolicyOnce sync.Once
	currentProviderPolicyDoc  providerPolicyDocument
	currentProviderPolicyErr  error
)

func ProviderPolicyBytes() []byte {
	return bytes.Clone(providerPolicyV22Day4B)
}

func ProviderPolicySHA256() string {
	sum := sha256.Sum256(providerPolicyV22Day4B)
	return hex.EncodeToString(sum[:])
}

func ProviderPolicyCatalogueVersion() (string, error) {
	policy, err := currentProviderPolicy()
	if err != nil {
		return "", err
	}
	return policy.CatalogueVersion, nil
}

func ProviderAllowedForCapability(
	capability string,
	provider string,
) error {
	policy, err := currentProviderPolicy()
	if err != nil {
		return err
	}
	return providerAdmitted(
		policy,
		capability,
		provider,
	)
}

func currentProviderPolicy() (
	providerPolicyDocument,
	error,
) {
	currentProviderPolicyOnce.Do(func() {
		currentProviderPolicyDoc,
			currentProviderPolicyErr =
			parseProviderPolicy(
				providerPolicyV22Day4B,
			)
	})

	if currentProviderPolicyErr != nil {
		return providerPolicyDocument{},
			currentProviderPolicyErr
	}

	return cloneProviderPolicy(
		currentProviderPolicyDoc,
	), nil
}

func parseProviderPolicy(
	raw []byte,
) (providerPolicyDocument, error) {
	if len(raw) == 0 {
		return providerPolicyDocument{},
			fmt.Errorf(
				"provider policy bytes are required",
			)
	}

	var policy providerPolicyDocument
	decoder := json.NewDecoder(
		bytes.NewReader(raw),
	)
	if err := decoder.Decode(&policy); err != nil {
		return providerPolicyDocument{},
			fmt.Errorf(
				"decode provider policy: %w",
				err,
			)
	}

	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return providerPolicyDocument{},
				fmt.Errorf(
					"provider policy contains trailing JSON",
				)
		}
		return providerPolicyDocument{},
			fmt.Errorf(
				"decode trailing provider policy content: %w",
				err,
			)
	}

	if err := validateProviderPolicy(policy); err != nil {
		return providerPolicyDocument{},
			fmt.Errorf(
				"validate provider policy: %w",
				err,
			)
	}

	return policy, nil
}

func validateProviderPolicy(
	policy providerPolicyDocument,
) error {
	if strings.TrimSpace(
		policy.CatalogueVersion,
	) == "" {
		return fmt.Errorf(
			"catalogue_version is required",
		)
	}

	if policy.AllowedProviders == nil {
		return fmt.Errorf(
			"allowed_providers is required",
		)
	}

	if len(policy.QualificationSnapshot) == 0 {
		return fmt.Errorf(
			"qualification_snapshot is required",
		)
	}

	for provider, record := range policy.QualificationSnapshot {
		if strings.TrimSpace(provider) == "" {
			return fmt.Errorf(
				"qualification snapshot contains empty provider",
			)
		}

		switch record.Status {
		case providerStatusDefined,
			providerStatusQualified,
			providerStatusDisabled:
		default:
			return fmt.Errorf(
				"provider %q has unsupported status %q",
				provider,
				record.Status,
			)
		}

		if record.Status != providerStatusDisabled &&
			len(record.Capabilities) == 0 {
			return fmt.Errorf(
				"provider %q has no capabilities",
				provider,
			)
		}

		if err := validateSortedUnique(
			"provider "+provider+" capabilities",
			record.Capabilities,
		); err != nil {
			return err
		}

		if err := validateSortedUnique(
			"provider "+provider+
				" required qualification",
			record.RequiredQualification,
		); err != nil {
			return err
		}

		required := make(
			map[string]struct{},
			len(record.RequiredQualification),
		)
		for _, capability := range record.RequiredQualification {
			required[capability] = struct{}{}

			state, exists :=
				record.Qualification[capability]
			if !exists {
				return fmt.Errorf(
					"provider %q required qualification %q is missing",
					provider,
					capability,
				)
			}

			switch state {
			case qualificationPending,
				qualificationGreen:
			default:
				return fmt.Errorf(
					"provider %q qualification %q has unsupported state %q",
					provider,
					capability,
					state,
				)
			}

			if record.Status ==
				providerStatusQualified &&
				state != qualificationGreen {
				return fmt.Errorf(
					"provider %q is qualified but required qualification %q=%q",
					provider,
					capability,
					state,
				)
			}
		}

		for capability, state := range record.Qualification {
			if _, exists :=
				required[capability]; !exists {
				return fmt.Errorf(
					"provider %q qualification %q is not declared required",
					provider,
					capability,
				)
			}
			switch state {
			case qualificationPending,
				qualificationGreen:
			default:
				return fmt.Errorf(
					"provider %q qualification %q has unsupported state %q",
					provider,
					capability,
					state,
				)
			}
		}

		if record.Status == providerStatusDisabled &&
			(len(record.RequiredQualification) != 0 ||
				len(record.Qualification) != 0) {
			return fmt.Errorf(
				"disabled provider %q must not carry qualification state",
				provider,
			)
		}

		if record.PhysicalProvider != "" {
			physical, exists :=
				policy.QualificationSnapshot[record.PhysicalProvider]
			if !exists {
				return fmt.Errorf(
					"provider %q references missing physical provider %q",
					provider,
					record.PhysicalProvider,
				)
			}

			if record.Status ==
				providerStatusQualified &&
				physical.Status !=
					providerStatusQualified {
				return fmt.Errorf(
					"qualified provider %q depends on unqualified physical provider %q",
					provider,
					record.PhysicalProvider,
				)
			}
		}
	}

	for capability, providers := range policy.AllowedProviders {
		if strings.TrimSpace(capability) == "" {
			return fmt.Errorf(
				"allowed_providers contains empty capability",
			)
		}

		if err := validateSortedUnique(
			"allowed providers for "+capability,
			providers,
		); err != nil {
			return err
		}

		for _, provider := range providers {
			record, exists :=
				policy.QualificationSnapshot[provider]
			if !exists {
				return fmt.Errorf(
					"allowed provider %q for capability %q has no qualification record",
					provider,
					capability,
				)
			}

			if record.Status !=
				providerStatusQualified {
				return fmt.Errorf(
					"allowed provider %q for capability %q has status %q",
					provider,
					capability,
					record.Status,
				)
			}

			if !containsString(
				record.Capabilities,
				capability,
			) {
				return fmt.Errorf(
					"allowed provider %q does not declare capability %q",
					provider,
					capability,
				)
			}
		}
	}

	return nil
}

func providerAdmitted(
	policy providerPolicyDocument,
	capability string,
	provider string,
) error {
	if strings.TrimSpace(capability) == "" {
		return fmt.Errorf(
			"provider capability is required",
		)
	}
	if strings.TrimSpace(provider) == "" {
		return fmt.Errorf(
			"provider identity is required",
		)
	}

	record, exists :=
		policy.QualificationSnapshot[provider]
	if !exists {
		return fmt.Errorf(
			"provider %q is not defined",
			provider,
		)
	}

	if !containsString(
		record.Capabilities,
		capability,
	) {
		return fmt.Errorf(
			"provider %q does not support capability %q",
			provider,
			capability,
		)
	}

	if record.Status != providerStatusQualified {
		return fmt.Errorf(
			"provider %q is not qualified: status=%q",
			provider,
			record.Status,
		)
	}

	for _, requirement := range record.RequiredQualification {
		if record.Qualification[requirement] !=
			qualificationGreen {
			return fmt.Errorf(
				"provider %q required qualification %q is not green",
				provider,
				requirement,
			)
		}
	}

	allowed, exists :=
		policy.AllowedProviders[capability]
	if !exists ||
		!containsString(allowed, provider) {
		return fmt.Errorf(
			"provider %q is not admitted for capability %q",
			provider,
			capability,
		)
	}

	if record.PhysicalProvider != "" {
		physical :=
			policy.QualificationSnapshot[record.PhysicalProvider]
		if physical.Status !=
			providerStatusQualified {
			return fmt.Errorf(
				"provider %q physical provider %q is not qualified",
				provider,
				record.PhysicalProvider,
			)
		}
	}

	return nil
}

func validateSortedUnique(
	name string,
	values []string,
) error {
	seen := make(map[string]struct{}, len(values))

	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf(
				"%s contains empty value",
				name,
			)
		}
		if _, duplicate := seen[value]; duplicate {
			return fmt.Errorf(
				"%s contains duplicate %q",
				name,
				value,
			)
		}
		seen[value] = struct{}{}
	}

	sorted := append(
		[]string(nil),
		values...,
	)
	sort.Strings(sorted)

	for i := range values {
		if values[i] != sorted[i] {
			return fmt.Errorf(
				"%s must be sorted",
				name,
			)
		}
	}

	return nil
}

func containsString(
	values []string,
	want string,
) bool {
	i := sort.SearchStrings(values, want)
	return i < len(values) &&
		values[i] == want
}

func cloneProviderPolicy(
	source providerPolicyDocument,
) providerPolicyDocument {
	clone := providerPolicyDocument{
		CatalogueVersion: source.CatalogueVersion,
		AllowedProviders: make(
			map[string][]string,
			len(source.AllowedProviders),
		),
		QualificationSnapshot: make(
			map[string]providerQualificationRecord,
			len(source.QualificationSnapshot),
		),
	}

	for capability, providers := range source.AllowedProviders {
		clone.AllowedProviders[capability] =
			append([]string(nil), providers...)
	}

	for provider, record := range source.QualificationSnapshot {
		copied := record
		copied.Capabilities =
			append([]string(nil), record.Capabilities...)
		copied.RequiredQualification =
			append(
				[]string(nil),
				record.RequiredQualification...,
			)
		copied.Qualification =
			make(
				map[string]string,
				len(record.Qualification),
			)
		for key, value := range record.Qualification {
			copied.Qualification[key] = value
		}

		clone.QualificationSnapshot[provider] =
			copied
	}

	return clone
}
