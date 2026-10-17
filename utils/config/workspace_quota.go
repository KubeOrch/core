package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/KubeOrch/core/models"
	"github.com/spf13/viper"
	"io"
	"sort"
)

func ParseWorkspaceQuotaLimits(raw string) (models.WorkspaceQuotaLimits, string, error) {
	if len(raw) > 8192 {
		return nil, "", models.ErrWorkspaceQuotaUnavailable
	}
	limits := models.DefaultWorkspaceQuotaLimits()
	if raw != "" {
		d := json.NewDecoder(bytes.NewBufferString(raw))
		d.UseNumber()
		t, e := d.Token()
		if e != nil || t != json.Delim('{') {
			return nil, "", models.ErrWorkspaceQuotaUnavailable
		}
		seen := map[string]bool{}
		for d.More() {
			t, e = d.Token()
			key, ok := t.(string)
			if e != nil || !ok || seen[key] {
				return nil, "", models.ErrWorkspaceQuotaUnavailable
			}
			seen[key] = true
			max, known := limits[key]
			var valueRaw any
			if !known || d.Decode(&valueRaw) != nil {
				return nil, "", models.ErrWorkspaceQuotaUnavailable
			}
			n, numeric := valueRaw.(json.Number)
			if !numeric {
				return nil, "", models.ErrWorkspaceQuotaUnavailable
			}
			value, err := n.Int64()
			if err != nil || value < 0 || value > max || (key == "members" && value == 0) {
				return nil, "", models.ErrWorkspaceQuotaUnavailable
			}
			limits[key] = value
		}
		if _, e = d.Token(); e != nil {
			return nil, "", models.ErrWorkspaceQuotaUnavailable
		}
		if _, e = d.Token(); e != io.EOF {
			return nil, "", models.ErrWorkspaceQuotaUnavailable
		}
	}
	keys := make([]string, 0, len(limits))
	for k := range limits {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	type entry struct {
		Family string
		Limit  int64
	}
	entries := make([]entry, 0, len(keys))
	for _, key := range keys {
		entries = append(entries, entry{key, limits[key]})
	}
	payload, _ := json.Marshal(struct {
		Profile string
		Entries []entry
	}{models.WorkspaceUsageProfile, entries})
	hash := sha256.Sum256(payload)
	return limits, hex.EncodeToString(hash[:]), nil
}
func WorkspaceQuotaLimits() (models.WorkspaceQuotaLimits, string, error) {
	return ParseWorkspaceQuotaLimits(viper.GetString("WORKSPACE_LIMITS_JSON"))
}
