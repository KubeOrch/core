package models

import (
	"encoding/json"
	"go.mongodb.org/mongo-driver/bson"
	"reflect"
	"strings"
	"testing"
)

func TestRegistrationResourcesKeepLegacyNilAndExplicitEmptyAcrossPersistence(t *testing.T) {
	for _, resources := range [][]AgentResource{nil, {}, {{Version: "v1", Resource: "pods"}}} {
		original := AgentRegistration{Resources: resources}
		encoded, err := bson.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		var decoded AgentRegistration
		if err = bson.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(resources, decoded.Resources) {
			t.Fatalf("BSON resource grant changed: %#v => %#v", resources, decoded.Resources)
		}
		encoded, err = json.Marshal(original)
		if err != nil {
			t.Fatal(err)
		}
		if resources == nil && !strings.Contains(string(encoded), `"resources":null`) {
			t.Fatal("legacy nil grant lost")
		}
		if resources != nil && len(resources) == 0 && !strings.Contains(string(encoded), `"resources":[]`) {
			t.Fatal("empty deny-all grant lost")
		}
		if err = json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(resources, decoded.Resources) {
			t.Fatal("JSON resource grant changed")
		}
	}
	// Old Mongo documents predate the resources field entirely.
	encoded, _ := bson.Marshal(bson.M{"name": "legacy"})
	var legacy AgentRegistration
	if err := bson.Unmarshal(encoded, &legacy); err != nil || legacy.Resources != nil {
		t.Fatal("missing legacy field not retained as nil")
	}
}
