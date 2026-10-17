package models

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

func (r *AgentRolloutProjection) UnmarshalJSON(raw []byte) error {
	type plain AgentRolloutProjection
	var p plain
	if DecodeAgentEvidence(raw, &p) != nil || !(*AgentRolloutProjection)(&p).Valid() {
		return ErrAgentEvidenceInvalid
	}
	*r = AgentRolloutProjection(p)
	return nil
}
func (r *AgentRolloutCoverage) UnmarshalJSON(raw []byte) error {
	type plain AgentRolloutCoverage
	var p plain
	if DecodeAgentEvidence(raw, &p) != nil || !(*AgentRolloutCoverage)(&p).Valid() {
		return ErrAgentEvidenceInvalid
	}
	*r = AgentRolloutCoverage(p)
	return nil
}
func rolloutOptionalKey(raw []byte, key string) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return ErrAgentEvidenceInvalid
	}
	seen := false
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return ErrAgentEvidenceInvalid
		}
		var body json.RawMessage
		if d.Decode(&body) != nil {
			return ErrAgentEvidenceInvalid
		}
		if strings.EqualFold(name, key) {
			if name != key || seen || bytes.Equal(bytes.TrimSpace(body), []byte("null")) {
				return ErrAgentEvidenceInvalid
			}
			seen = true
		}
	}
	if _, err = d.Token(); err != nil {
		return ErrAgentEvidenceInvalid
	}
	if _, err = d.Token(); err != io.EOF {
		return ErrAgentEvidenceInvalid
	}
	return nil
}
func (r *AgentObservedObject) UnmarshalJSON(raw []byte) error {
	type plain AgentObservedObject
	if rolloutOptionalKey(raw, "rollout") != nil {
		return ErrAgentEvidenceInvalid
	}
	var p plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil {
		return ErrAgentEvidenceInvalid
	}
	*r = AgentObservedObject(p)
	return nil
}
func (r *AgentObservationBatch) UnmarshalJSON(raw []byte) error {
	type plain AgentObservationBatch
	if rolloutOptionalKey(raw, "rolloutCoverage") != nil {
		return ErrAgentEvidenceInvalid
	}
	var p plain
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil {
		return ErrAgentEvidenceInvalid
	}
	*r = AgentObservationBatch(p)
	return nil
}

// ObservedResource embeds AgentObservedObject but adds an inventory ID. Give
// it an explicit decoder so the embedded transport decoder does not consume
// the entire inventory row or reject its legitimate ID field.
func (r *ObservedResource) UnmarshalJSON(raw []byte) error {
	type observedPlain AgentObservedObject
	var decoded struct {
		ID string `json:"id"`
		observedPlain
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&decoded) != nil {
		return ErrAgentEvidenceInvalid
	}
	r.ID = decoded.ID
	r.AgentObservedObject = AgentObservedObject(decoded.observedPlain)
	return nil
}
