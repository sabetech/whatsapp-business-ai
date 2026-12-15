package datasource

import (
	"encoding/json"
	"testing"
)

func TestAccess(t *testing.T) {
	open := NewAccess(nil, nil)
	restricted := NewAccess([]string{"customers", "sales"}, nil)
	denied := NewAccess(nil, []string{"users_authentication"})

	cases := []struct {
		access *Access
		name   string
		want   bool
	}{
		{open, "customers", true},
		{open, "_superusers", false},
		{open, "../_superusers", false},
		{open, "customers/records", false},
		{open, "students; drop", false},
		{open, "", false},
		{open, "app_settings", false},
		{NewAccess([]string{"app_settings"}, nil), "app_settings", false},
		{restricted, "customers", true},
		{restricted, "inventory", false},
		{denied, "users_authentication", false},
		{denied, "students", true},
	}
	for _, tc := range cases {
		if got := tc.access.Allowed(tc.name); got != tc.want {
			t.Errorf("Allowed(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSensitiveFields(t *testing.T) {
	for _, name := range []string{"password", "passwordHash", "tokenKey", "email", "api_key", "app_secret", "verification_code", "otp", "bank_account_no", "ifsc_code", "adhar_no", "samagra_id", "saas_key", "national_identification_no", "biometric_device_data", "parent_app_key"} {
		if !IsSensitiveField(name) {
			t.Errorf("%q should be sensitive", name)
		}
	}
	for _, name := range []string{"name", "total_amount", "guardian_phone", "hotpot", "status", "admission_no", "roll_no", "bank_name", "amount_detail"} {
		if IsSensitiveField(name) {
			t.Errorf("%q should not be sensitive", name)
		}
	}

	rec := map[string]any{"name": "A", "password": "x", "parent.email": "e", "nested": map[string]any{"tokenKey": "t", "ok": 1}}
	Redact(rec)
	if _, ok := rec["password"]; ok {
		t.Error("password not redacted")
	}
	if _, ok := rec["parent.email"]; ok {
		t.Error("dotted email not redacted")
	}
	if _, ok := rec["nested"].(map[string]any)["tokenKey"]; ok {
		t.Error("nested token not redacted")
	}
}

func TestFilterValidate(t *testing.T) {
	parse := func(s string) Filter {
		var f Filter
		if err := json.Unmarshal([]byte(s), &f); err != nil {
			t.Fatalf("unmarshal %s: %v", s, err)
		}
		return f
	}

	valid := []string{
		`[]`,
		`[{"field":"status","op":"=","value":"approved"}]`,
		`[{"field":"total","op":">","value":10}]`,
		`[{"field":"customer_id.name","op":"contains","value":"Kofi"}]`,
		`[{"field":"status","op":"in","values":["a","b"]}]`,
		`[{"field":"deleted_at","op":"empty"}]`,
		`[{"any":[{"field":"name","op":"contains","value":"x"},{"field":"phone","op":"contains","value":"024"}]}]`,
	}
	for _, s := range valid {
		if err := parse(s).Validate(); err != nil {
			t.Errorf("%s: unexpected error %v", s, err)
		}
	}

	invalid := []string{
		`[{"field":"status","op":"LIKE","value":"x"}]`,
		`[{"field":"status","op":"="}]`,
		`[{"field":"status; drop","op":"=","value":"x"}]`,
		`[{"field":"password","op":"=","value":"x"}]`,
		`[{"field":"created_by.email","op":"=","value":"x"}]`,
		`[{"field":"status","op":"in"}]`,
		`[{"field":"status","op":"=","value":{"a":1}}]`,
		`[{"any":[{"any":[{"field":"a","op":"empty"}]}]}]`,
		`[{"field":"a","op":"=","value":"x","any":[{"field":"b","op":"empty"}]}]`,
		`[{"field":"date:month","op":"=","value":"x"}]`,
	}
	for _, s := range invalid {
		if err := parse(s).Validate(); err == nil {
			t.Errorf("%s: expected an error", s)
		}
	}
}

func TestValidatePathBuckets(t *testing.T) {
	if err := ValidatePath("date_time:month", true); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"date_time:hour", "a.b.c.d.e.f", "", "1abc"} {
		if ValidatePath(bad, true) == nil {
			t.Errorf("ValidatePath(%q) should fail", bad)
		}
	}
}

func TestSortGroups(t *testing.T) {
	rows := []GroupRow{
		{Key: "a", Labels: map[string]any{"x": "a"}, Values: map[string]any{"count": 1, "sum_v": 5.0}},
		{Key: "b", Labels: map[string]any{"x": "b"}, Values: map[string]any{"count": 3, "sum_v": 2.0}},
		{Key: "c", Labels: map[string]any{"x": "c"}, Values: map[string]any{"count": 2, "sum_v": 9.0}},
	}
	got := SortGroups(rows, AggQuery{Metrics: []Metric{{Op: "sum", Field: "v"}}, Limit: 2})
	if len(got) != 2 || got[0]["sum_v"] != 9.0 || got[1]["sum_v"] != 5.0 {
		t.Errorf("by first metric: %v", got)
	}
	got = SortGroups(rows, AggQuery{SortBy: "group", Asc: true})
	if got[0]["group"].(map[string]any)["x"] != "a" {
		t.Errorf("by group: %v", got)
	}
}
