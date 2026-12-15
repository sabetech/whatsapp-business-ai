package app

import (
	"strings"
	"testing"
)

func TestRegistryLookups(t *testing.T) {
	opk := &Org{ID: "opk", PhoneNumberID: "111", ChatAPIKey: "key1"}
	school := &Org{ID: "school", PhoneNumberID: "222", ChatAPIKey: "key2"}
	apiOnly := &Org{ID: "api-only", ChatAPIKey: "key3"}

	r, err := NewRegistry([]*Org{opk, school, apiOnly})
	if err != nil {
		t.Fatal(err)
	}

	if r.ByPhoneNumberID("111") != opk || r.ByPhoneNumberID("222") != school {
		t.Error("phone number lookup returned the wrong organization")
	}
	if r.ByPhoneNumberID("") != nil || r.ByPhoneNumberID("333") != nil {
		t.Error("unknown or empty number matched an organization")
	}
	if r.ByChatKey("key1") != opk || r.ByChatKey("key2") != school || r.ByChatKey("key3") != apiOnly {
		t.Error("chat key lookup returned the wrong organization")
	}
	if r.ByChatKey("") != nil || r.ByChatKey("key") != nil {
		t.Error("empty or partial key matched an organization")
	}
	if r.Get("school") != school || len(r.All()) != 3 {
		t.Error("Get/All wrong")
	}
}

func TestRegistryRejectsDuplicates(t *testing.T) {
	cases := map[string][]*Org{
		"id":     {{ID: "a"}, {ID: "a"}},
		"number": {{ID: "a", PhoneNumberID: "1"}, {ID: "b", PhoneNumberID: "1"}},
		"key":    {{ID: "a", ChatAPIKey: "k"}, {ID: "b", ChatAPIKey: "k"}},
	}
	for name, orgs := range cases {
		if _, err := NewRegistry(orgs); err == nil || !strings.Contains(err.Error(), "\"") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
