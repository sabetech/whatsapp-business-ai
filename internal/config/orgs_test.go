package config

import (
	"strings"
	"testing"
)

func env(vars map[string]string) LookupFunc {
	return func(k string) (string, bool) {
		v, ok := vars[k]
		return v, ok
	}
}

var testEnv = env(map[string]string{
	"OPK_PB_PASSWORD": "pw1",
	"OPK_WA_TOKEN":    "tok1",
	"OPK_CHAT_KEY":    "key1",
	"SCH_PB_PASSWORD": "pw2",
	"SCH_WA_TOKEN":    "tok2",
	"SCH_CHAT_KEY":    "key2",
})

const twoOrgs = `{"orgs": [
  {"id": "opk", "name": "OPK", "profile": "opk", "currency": "ghs",
   "chat_api_key_env": "OPK_CHAT_KEY",
   "data_source": {"type": "pocketbase", "url": "http://pb1", "email": "a@b.c", "password_env": "OPK_PB_PASSWORD"},
   "whatsapp": {"phone_number_id": "111", "access_token_env": "OPK_WA_TOKEN"}},
  {"id": "school", "timezone": "Africa/Lagos", "country_code": "+234",
   "chat_api_key_env": "SCH_CHAT_KEY",
   "data_source": {"type": "pocketbase", "url": "http://pb2", "email": "x@y.z", "password_env": "SCH_PB_PASSWORD"},
   "whatsapp": {"phone_number_id": "222", "access_token_env": "SCH_WA_TOKEN"}}
]}`

func TestParseOrgs(t *testing.T) {
	orgs, err := ParseOrgs([]byte(twoOrgs), testEnv)
	if err != nil {
		t.Fatal(err)
	}
	if len(orgs) != 2 {
		t.Fatalf("got %d orgs", len(orgs))
	}

	opk, sch := orgs[0], orgs[1]
	if opk.ID != "opk" || opk.Profile != "opk" || opk.Currency != "GHS" ||
		opk.PocketBasePassword != "pw1" || opk.ChatAPIKey != "key1" ||
		opk.WhatsAppPhoneNumberID != "111" || opk.WhatsAppAccessToken != "tok1" ||
		opk.Location.String() != "Africa/Accra" || opk.DefaultCountryCode != "233" {
		t.Errorf("opk = %+v", opk)
	}
	if sch.Name != "school" || sch.Profile != "" || sch.Location.String() != "Africa/Lagos" ||
		sch.DefaultCountryCode != "234" || sch.WhatsAppAccessToken != "tok2" {
		t.Errorf("school = %+v", sch)
	}
}

func TestParseOrgsRejects(t *testing.T) {
	cases := map[string]struct{ old, new, want string }{
		"duplicate id":     {`"id": "school"`, `"id": "opk"`, "defined twice"},
		"shared number":    {`"phone_number_id": "222"`, `"phone_number_id": "111"`, "share WhatsApp number"},
		"shared chat key":  {`"SCH_CHAT_KEY"`, `"OPK_CHAT_KEY"`, "share a chat API key"},
		"missing secret":   {`"SCH_WA_TOKEN"`, `"NOT_SET"`, "NOT_SET"},
		"no token env":     {`, "access_token_env": "SCH_WA_TOKEN"`, ``, "access_token_env is required"},
		"bad id":           {`"id": "school"`, `"id": "My School"`, "lowercase"},
		"unknown field":    {`"timezone"`, `"time_zone"`, "unknown field"},
		"unsupported type": {`"type": "pocketbase", "url": "http://pb2"`, `"type": "oracle", "url": "http://pb2"`, "unsupported"},
		"bad timezone":     {`"Africa/Lagos"`, `"Mars/Base"`, "invalid timezone"},
		"empty number":     {`"phone_number_id": "222"`, `"phone_number_id": ""`, "phone_number_id is required"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			data := strings.Replace(twoOrgs, tc.old, tc.new, 1)
			if data == twoOrgs {
				t.Fatalf("test edit %q did not apply", tc.old)
			}
			_, err := ParseOrgs([]byte(data), testEnv)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestParseOrgsEmpty(t *testing.T) {
	if _, err := ParseOrgs([]byte(`{"orgs": []}`), testEnv); err == nil {
		t.Error("empty org list accepted")
	}
}

func TestParseMySQLOrg(t *testing.T) {
	data := `{"orgs": [{"id": "school", "profile": "smartschool", "staff_roles": ["Admin", "Teacher"],
	  "data_source": {"type": "mysql", "host": "db.example", "port": 3307, "database": "smartschool",
	                  "user": "assistant_ro", "password_env": "SCH_PB_PASSWORD", "tls": "true"},
	  "whatsapp": {"phone_number_id": "222", "access_token_env": "SCH_WA_TOKEN"}}]}`
	orgs, err := ParseOrgs([]byte(data), testEnv)
	if err != nil {
		t.Fatal(err)
	}
	o := orgs[0]
	if o.DataSource != "mysql" || o.MySQLHost != "db.example" || o.MySQLPort != 3307 || o.MySQLDatabase != "smartschool" ||
		o.MySQLUser != "assistant_ro" || o.MySQLPassword != "pw2" || o.MySQLTLS != "true" ||
		len(o.StaffRoles) != 2 || o.Profile != "smartschool" {
		t.Errorf("org = %+v", o)
	}

	for _, bad := range []string{
		strings.Replace(data, `"host": "db.example", `, ``, 1),
		strings.Replace(data, `"tls": "true"`, `"tls": "maybe"`, 1),
		strings.Replace(data, `"SCH_PB_PASSWORD"`, `"NOPE"`, 1),
	} {
		if _, err := ParseOrgs([]byte(bad), testEnv); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}

func TestParseBilling(t *testing.T) {
	data := `{"orgs": [{"id": "school", "profile": "smartschool", "currency": "GHS",
	  "data_source": {"type": "mysql", "host": "db", "database": "ss", "user": "ro", "password_env": "SCH_PB_PASSWORD"},
	  "whatsapp": {"phone_number_id": "222", "access_token_env": "SCH_WA_TOKEN"},
	  "billing": {"free_days": 30, "monthly_question_limit": 150, "paystack_secret_key_env": "PAYSTACK_KEY",
	              "receipt_email_domain": "example.com",
	              "plans": [{"id": "month", "label": "1 month", "amount": 10, "days": 30},
	                        {"id": "term", "label": "1 term", "amount": 25, "days": 91}]}}]}`
	lookup := func(k string) (string, bool) {
		if k == "PAYSTACK_KEY" {
			return "sk_test_x", true
		}
		return testEnv(k)
	}
	orgs, err := ParseOrgs([]byte(data), lookup)
	if err != nil {
		t.Fatal(err)
	}
	b := orgs[0].Billing
	if b == nil || b.FreeDays != 30 || b.Currency != "GHS" || b.MonthlyLimit != 150 || b.PaystackSecretKey != "sk_test_x" ||
		b.EmailDomain != "example.com" || len(b.Plans) != 2 || b.Plans[1].Amount != 25 || b.Plans[1].Days != 91 {
		t.Fatalf("billing = %+v", b)
	}

	for _, bad := range []string{
		strings.Replace(data, `"PAYSTACK_KEY"`, `"NOPE"`, 1),
		strings.Replace(data, `"profile": "smartschool"`, `"profile": "opk"`, 1),
		strings.Replace(data, `"amount": 10`, `"amount": 0`, 1),
		strings.Replace(data, `"id": "term"`, `"id": "month"`, 1),
		strings.Replace(data, `"example.com"`, `"me@example.com"`, 1),
		strings.Replace(data, `"currency": "GHS",`, ``, 1),
	} {
		if _, err := ParseOrgs([]byte(bad), lookup); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}
