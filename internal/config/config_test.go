package config

import "testing"

// Without ORGS_FILE, the single-business variables still describe one
// organization (the existing OPK deployment).
func TestLoadLegacyEnv(t *testing.T) {
	for k, v := range map[string]string{
		"ORGS_FILE":                "",
		"ORGS_JSON":                "",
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
		"ORGS_FILE": "", "ORGS_JSON": "", "OPENROUTER_API_KEY": "or", "OPENROUTER_MODEL": "m",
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

func TestLoadQueueSettings(t *testing.T) {
	base := map[string]string{
		"ORGS_FILE": "", "ORGS_JSON": "", "OPENROUTER_API_KEY": "or", "OPENROUTER_MODEL": "m",
		"CHAT_API_KEY": "chat", "POCKETBASE_URL": "http://pb", "POCKETBASE_EMAIL": "a@b.c",
		"POCKETBASE_PASSWORD": "pw", "WHATSAPP_PHONE_NUMBER_ID": "", "WHATSAPP_ACCESS_TOKEN": "",
	}
	for name, tc := range map[string]struct {
		env map[string]string
		ok  bool
	}{
		"defaults":        {map[string]string{"QUEUE": "", "DEDUPE": "", "WORKERS": ""}, true},
		"sqs with url":    {map[string]string{"QUEUE": "sqs", "SQS_QUEUE_URL": "https://q"}, true},
		"sqs without url": {map[string]string{"QUEUE": "sqs", "SQS_QUEUE_URL": ""}, false},
		"dynamo no table": {map[string]string{"DEDUPE": "dynamodb", "DEDUPE_TABLE": ""}, false},
		"unknown queue":   {map[string]string{"QUEUE": "redis"}, false},
		"bad workers":     {map[string]string{"WORKERS": "0"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			for k, v := range base {
				t.Setenv(k, v)
			}
			for _, k := range []string{"QUEUE", "SQS_QUEUE_URL", "DEDUPE", "DEDUPE_TABLE", "WORKERS"} {
				t.Setenv(k, "")
			}
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := Load()
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if name == "defaults" && (cfg.Queue != "memory" || cfg.Dedupe != "memory" || cfg.Workers != 4) {
				t.Errorf("defaults = %s %s %d", cfg.Queue, cfg.Dedupe, cfg.Workers)
			}
		})
	}
}

func TestLoadOrgsJSON(t *testing.T) {
	orgs := `{"orgs":[{"id":"opk","name":"OPK","profile":"opk","chat_api_key_env":"OPK_KEY",
		"data_source":{"type":"pocketbase","url":"http://pb","email":"a@b.c","password_env":"OPK_PW"}}]}`
	for k, v := range map[string]string{
		"ORGS_FILE": "", "ORGS_JSON": orgs, "OPENROUTER_API_KEY": "or", "OPENROUTER_MODEL": "m",
		"OPK_KEY": "key", "OPK_PW": "pw", "QUEUE": "", "DEDUPE": "", "WORKERS": "",
		"LISTEN_HOST": "0.0.0.0",
	} {
		t.Setenv(k, v)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Orgs) != 1 || cfg.Orgs[0].ID != "opk" || cfg.Orgs[0].ChatAPIKey != "key" {
		t.Errorf("orgs = %+v", cfg.Orgs)
	}
	if cfg.ListenHost != "0.0.0.0" {
		t.Errorf("ListenHost = %q", cfg.ListenHost)
	}

	t.Setenv("ORGS_FILE", "orgs.json")
	if _, err := Load(); err == nil {
		t.Error("ORGS_FILE and ORGS_JSON together were accepted")
	}
}
