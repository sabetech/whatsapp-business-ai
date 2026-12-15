package config

import "testing"

// Without ORGS_FILE, the single-business variables still describe one
// organization (the existing OPK deployment).
func TestLoadLegacyEnv(t *testing.T) {
	for k, v := range map[string]string{
		"ORGS_FILE":                "",
		"OPENROUTER_API_KEY":       "or",
		"OPENROUTER_MODEL":         "m",
		"CHAT_API_KEY":             "chat",
		"DATA_SOURCE":              "pocketbase",
		"POCKETBASE_URL":           "http://pb",
		"POCKETBASE_EMAIL":         "a@b.c",
		"POCKETBASE_PASSWORD":      "pw",
		"WHATSAPP_PHONE_NUMBER_ID": "111",
		"WHATSAPP_ACCESS_TOKEN":    "tok",
		"WHATSAPP_APP_SECRET":      "sec",
		"WHATSAPP_VERIFY_TOKEN":    "ver",
		"CURRENCY":                 "ghs",
		"BUSINESS_TIMEZONE":        "Africa/Accra",
	} {
		t.Setenv(k, v)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WhatsAppEnabled || len(cfg.Orgs) != 1 {
		t.Fatalf("cfg = %+v", cfg)
	}
	o := cfg.Orgs[0]
	if o.ID != "default" || o.Profile != "opk" || o.ChatAPIKey != "chat" ||
		o.WhatsAppPhoneNumberID != "111" || o.WhatsAppAccessToken != "tok" ||
		o.PocketBasePassword != "pw" || o.Currency != "GHS" {
		t.Errorf("org = %+v", o)
	}
}

func TestLoadLegacyWhatsAppNeedsAppSecret(t *testing.T) {
	for k, v := range map[string]string{
		"ORGS_FILE": "", "OPENROUTER_API_KEY": "or", "OPENROUTER_MODEL": "m",
		"CHAT_API_KEY": "chat", "POCKETBASE_URL": "http://pb", "POCKETBASE_EMAIL": "a@b.c",
		"POCKETBASE_PASSWORD": "pw", "WHATSAPP_PHONE_NUMBER_ID": "111",
		"WHATSAPP_ACCESS_TOKEN": "tok", "WHATSAPP_APP_SECRET": "", "WHATSAPP_VERIFY_TOKEN": "ver",
	} {
		t.Setenv(k, v)
	}
	if _, err := Load(); err == nil {
		t.Error("WhatsApp without an app secret was accepted")
	}
}
