package handlers

import (
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestConfinedBuildRequestRejectsRawSecretsSpoofingAliasesDuplicatesAndNull(t *testing.T) {
	valid := `{"componentId":"app","sourceUrl":"https://source.example/repo.git","sourceCommit":"` + strings.Repeat("a", 40) + `","registryCredential":{"kind":"registry","id":"` + strings.Repeat("a", 24) + `","revision":1},"imageRepository":"team/app","expectedApplicationRevision":0}`
	_, err := buildRequest([]byte(valid))
	require.NoError(t, err)
	for _, bad := range []string{strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","buildArgs":{"TOKEN":"secret"}`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","workspaceId":"spoofed"`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","componentId":"other"`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":null`, 1), strings.Replace(valid, `"componentId":"app"`, `"ComponentId":"app"`, 1), strings.Replace(valid, `"componentId":"app"`, `"componentId":"app","ContextPath":"../outside"`, 1), strings.Replace(valid, `"kind":"registry"`, `"Kind":"registry"`, 1), strings.Replace(valid, `"revision":1`, `"revision":1,"revision":2`, 1), strings.Replace(valid, `"revision":1`, `"revision":null`, 1), valid + "{}"} {
		_, err := buildRequest([]byte(bad))
		require.Error(t, err, bad)
	}
}
