package models

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PluginSupportStatus says whether a catalogue entry has passed the roadmap
// integration contract. It describes the catalogue entry only. It never
// reports whether an operator or its CRDs are installed or healthy in a
// cluster, and workspace enablement does not change it.
type PluginSupportStatus string

const (
	// PluginSupportExperimental marks an authoring extension that has not
	// passed the integration contract. It is the default for built-ins.
	PluginSupportExperimental PluginSupportStatus = "experimental"
	// PluginSupportCompatible marks an entry that passed the integration
	// contract against a tested version. It requires an evidence reference.
	PluginSupportCompatible PluginSupportStatus = "compatible"
	// PluginSupportDeprecated marks an entry that is kept for existing
	// workflows but should not be chosen for new work.
	PluginSupportDeprecated PluginSupportStatus = "deprecated"
	// PluginSupportUnsupported marks an entry that is known not to work.
	PluginSupportUnsupported PluginSupportStatus = "unsupported"
)

// Bounds for the optional free-text support metadata.
const (
	PluginSupportReasonMaxLength        = 512
	PluginSupportTestedVersionMaxLength = 64
	PluginSupportEvidenceMaxLength      = 512
)

var (
	ErrPluginSupportStatusUnknown    = errors.New("unknown plugin support status")
	ErrPluginSupportEvidenceRequired = errors.New("compatible plugin support requires an evidence reference and a tested version")
	ErrPluginSupportMetadataInvalid  = errors.New("invalid plugin support metadata")
)

// Known reports whether the status is one this server understands. Values
// that are not known, including ones a newer server may add, are kept as
// they are when decoded so that older readers do not fail; such readers must
// treat them as not compatible.
func (s PluginSupportStatus) Known() bool {
	switch s {
	case PluginSupportExperimental, PluginSupportCompatible, PluginSupportDeprecated, PluginSupportUnsupported:
		return true
	}
	return false
}

// PluginSupport is the support metadata of a catalogue entry.
type PluginSupport struct {
	Status PluginSupportStatus `json:"status" bson:"status"`
	// Reason explains the status in plain text.
	Reason string `json:"reason,omitempty" bson:"reason,omitempty"`
	// TestedVersion is the adapter or extension version the evidence covers.
	TestedVersion string `json:"testedVersion,omitempty" bson:"tested_version,omitempty"`
	// Evidence is a reference (for example an issue, test or document path)
	// to the compatibility evidence. It is never a credential.
	Evidence string `json:"evidence,omitempty" bson:"evidence,omitempty"`
}

// IsCompatible reports whether the entry is a tested integration. Only a
// known compatible status with evidence counts.
func (s PluginSupport) IsCompatible() bool {
	return s.Status == PluginSupportCompatible && s.Validate() == nil
}

// Normalized returns the metadata with an omitted status replaced by the
// honest default, experimental. Unknown statuses are kept unchanged.
func (s PluginSupport) Normalized() PluginSupport {
	if s.Status == "" {
		s.Status = PluginSupportExperimental
	}
	return s
}

// Validate checks support metadata before it is published in the catalogue.
func (s PluginSupport) Validate() error {
	if !s.Status.Known() {
		return fmt.Errorf("%w: %q", ErrPluginSupportStatusUnknown, s.Status)
	}
	for _, field := range []struct {
		name  string
		value string
		max   int
	}{
		{"reason", s.Reason, PluginSupportReasonMaxLength},
		{"testedVersion", s.TestedVersion, PluginSupportTestedVersionMaxLength},
		{"evidence", s.Evidence, PluginSupportEvidenceMaxLength},
	} {
		if !safeSupportText(field.value, field.max) {
			return fmt.Errorf("%w: %s", ErrPluginSupportMetadataInvalid, field.name)
		}
	}
	if s.Status == PluginSupportCompatible && (strings.TrimSpace(s.Evidence) == "" || strings.TrimSpace(s.TestedVersion) == "") {
		return ErrPluginSupportEvidenceRequired
	}
	return nil
}

func safeSupportText(value string, max int) bool {
	if len(value) > max || !utf8.ValidString(value) || value != strings.TrimSpace(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ValidateCatalogue checks the support metadata of every entry.
func ValidateCatalogue(plugins []Plugin) error {
	for _, plugin := range plugins {
		if err := plugin.Support.Validate(); err != nil {
			return fmt.Errorf("plugin %q: %w", plugin.ID, err)
		}
	}
	return nil
}

const defaultBuiltInSupportReason = "Authoring extension only; it has not passed the integration contract."

// withDefaultPluginSupport gives every entry without a status the
// experimental default and panics on invalid metadata, so a built-in entry
// cannot claim compatibility without evidence.
func withDefaultPluginSupport(plugins []Plugin) []Plugin {
	for i := range plugins {
		if plugins[i].Support.Status == "" {
			plugins[i].Support = PluginSupport{Status: PluginSupportExperimental, Reason: defaultBuiltInSupportReason}
		}
	}
	if err := ValidateCatalogue(plugins); err != nil {
		panic(err)
	}
	return plugins
}
