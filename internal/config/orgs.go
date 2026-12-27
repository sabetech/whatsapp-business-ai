package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// orgsFile is the JSON layout of ORGS_FILE. Secrets are never written in the
// file: fields ending in _env name the environment variable holding the
// secret, so they can come from AWS Secrets Manager, a .env file, etc.
//
//	{
//	  "orgs": [{
//	    "id": "opk",
//	    "name": "OPK",
//	    "profile": "opk",
//	    "currency": "GHS",
//	    "timezone": "Africa/Accra",
//	    "country_code": "233",
//	    "chat_api_key_env": "OPK_CHAT_API_KEY",
//	    "data_source": {
//	      "type": "pocketbase",
//	      "url": "http://127.0.0.1:8090",
//	      "email": "bot@example.com",
//	      "password_env": "OPK_POCKETBASE_PASSWORD"
//	    },
//	    "whatsapp": {
//	      "phone_number_id": "123456789012345",
//	      "access_token_env": "OPK_WHATSAPP_ACCESS_TOKEN"
//	    }
//	  }]
//	}
type orgsFile struct {
	Orgs []orgEntry `json:"orgs"`
}

type orgEntry struct {
	ID                 string   `json:"id"`
	Name               string   `json:"name"`
	Profile            string   `json:"profile"`
	Currency           string   `json:"currency"`
	Timezone           string   `json:"timezone"`
	CountryCode        string   `json:"country_code"`
	AllowedCollections []string `json:"allowed_collections"`
	DeniedCollections  []string `json:"denied_collections"`
	ChatAPIKeyEnv      string   `json:"chat_api_key_env"`
	StaffRoles         []string `json:"staff_roles"`

	DataSource struct {
		Type        string `json:"type"`
		URL         string `json:"url"`
		Email       string `json:"email"`
		PasswordEnv string `json:"password_env"`
		// MySQL
		Host     string `json:"host"`
		Port     int    `json:"port"`
		Database string `json:"database"`
		User     string `json:"user"`
		TLS      string `json:"tls"`
	} `json:"data_source"`

	WhatsApp *struct {
		PhoneNumberID  string `json:"phone_number_id"`
		AccessTokenEnv string `json:"access_token_env"`
	} `json:"whatsapp"`

	Billing *struct {
		FreeDays             int    `json:"free_days"`
		Currency             string `json:"currency"`
		MonthlyQuestionLimit int    `json:"monthly_question_limit"`
		PaystackSecretKeyEnv string `json:"paystack_secret_key_env"`
		ReceiptEmailDomain   string `json:"receipt_email_domain"`
		Plans                []struct {
			ID     string  `json:"id"`
			Label  string  `json:"label"`
			Amount float64 `json:"amount"`
			Days   int     `json:"days"`
		} `json:"plans"`
	} `json:"billing"`
}

var orgIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// LookupFunc reads an environment variable (os.LookupEnv in production).
type LookupFunc func(key string) (string, bool)

// LoadOrgsFile reads and validates an organizations file, resolving each
// *_env secret through lookup.
func LoadOrgsFile(path string, lookup LookupFunc) ([]OrgConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read ORGS_FILE: %w", err)
	}
	orgs, err := ParseOrgs(data, lookup)
	if err != nil {
		return nil, fmt.Errorf("ORGS_FILE %s: %w", path, err)
	}
	return orgs, nil
}

// ParseOrgs parses and validates an organizations file's contents.
func ParseOrgs(data []byte, lookup LookupFunc) ([]OrgConfig, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // catch typos such as "phone_numberid"

	var file orgsFile
	if err := dec.Decode(&file); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if len(file.Orgs) == 0 {
		return nil, fmt.Errorf("no organizations defined")
	}

	secret := func(org, field, envName string, required bool) (string, error) {
		if envName == "" {
			if required {
				return "", fmt.Errorf("organization %q: %s is required", org, field)
			}
			return "", nil
		}
		v, ok := lookup(envName)
		if !ok || strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("organization %q: environment variable %s (%s) is not set", org, envName, field)
		}
		return strings.TrimSpace(v), nil
	}

	var (
		orgs     []OrgConfig
		ids      = map[string]bool{}
		phoneIDs = map[string]string{}
		chatKeys = map[string]string{}
	)

	for i, e := range file.Orgs {
		if !orgIDPattern.MatchString(e.ID) {
			return nil, fmt.Errorf("organization #%d: id %q must be lowercase letters, digits and dashes", i+1, e.ID)
		}
		if ids[e.ID] {
			return nil, fmt.Errorf("organization %q is defined twice", e.ID)
		}
		ids[e.ID] = true

		org := OrgConfig{
			ID:                 e.ID,
			Name:               strings.TrimSpace(e.Name),
			Profile:            strings.ToLower(strings.TrimSpace(e.Profile)),
			DataSource:         strings.ToLower(strings.TrimSpace(e.DataSource.Type)),
			AllowedCollections: e.AllowedCollections,
			DeniedCollections:  e.DeniedCollections,
			Currency:           strings.ToUpper(strings.TrimSpace(e.Currency)),
			DefaultCountryCode: strings.TrimPrefix(strings.TrimSpace(e.CountryCode), "+"),
			StaffRoles:         e.StaffRoles,
		}
		if org.Name == "" {
			org.Name = org.ID
		}
		if org.DefaultCountryCode == "" {
			org.DefaultCountryCode = "233"
		}

		tz := e.Timezone
		if tz == "" {
			tz = "Africa/Accra"
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return nil, fmt.Errorf("organization %q: invalid timezone %q: %w", e.ID, tz, err)
		}
		org.Location = loc

		switch org.DataSource {
		case "pocketbase":
			org.PocketBaseURL = strings.TrimSpace(e.DataSource.URL)
			org.PocketBaseEmail = strings.TrimSpace(e.DataSource.Email)
			if org.PocketBaseURL == "" || org.PocketBaseEmail == "" {
				return nil, fmt.Errorf("organization %q: pocketbase data_source needs url and email", e.ID)
			}
			if org.PocketBasePassword, err = secret(e.ID, "data_source.password_env", e.DataSource.PasswordEnv, true); err != nil {
				return nil, err
			}
		case "mysql":
			ds := e.DataSource
			org.MySQLHost = strings.TrimSpace(ds.Host)
			org.MySQLPort = ds.Port
			org.MySQLDatabase = strings.TrimSpace(ds.Database)
			org.MySQLUser = strings.TrimSpace(ds.User)
			org.MySQLTLS = strings.ToLower(strings.TrimSpace(ds.TLS))
			if org.MySQLHost == "" || org.MySQLDatabase == "" || org.MySQLUser == "" {
				return nil, fmt.Errorf("organization %q: mysql data_source needs host, database and user", e.ID)
			}
			switch org.MySQLTLS {
			case "", "false", "true", "skip-verify", "preferred":
			default:
				return nil, fmt.Errorf("organization %q: data_source.tls must be true, false, skip-verify or preferred", e.ID)
			}
			if org.MySQLPassword, err = secret(e.ID, "data_source.password_env", e.DataSource.PasswordEnv, true); err != nil {
				return nil, err
			}
		case "":
			return nil, fmt.Errorf("organization %q: data_source.type is required", e.ID)
		default:
			return nil, fmt.Errorf("organization %q: unsupported data_source.type %q: use pocketbase or mysql", e.ID, org.DataSource)
		}

		if org.ChatAPIKey, err = secret(e.ID, "chat_api_key_env", e.ChatAPIKeyEnv, false); err != nil {
			return nil, err
		}
		if org.ChatAPIKey != "" {
			if other, dup := chatKeys[org.ChatAPIKey]; dup {
				return nil, fmt.Errorf("organizations %q and %q share a chat API key; each needs its own", other, e.ID)
			}
			chatKeys[org.ChatAPIKey] = e.ID
		}

		if e.WhatsApp != nil {
			org.WhatsAppPhoneNumberID = strings.TrimSpace(e.WhatsApp.PhoneNumberID)
			if org.WhatsAppPhoneNumberID == "" {
				return nil, fmt.Errorf("organization %q: whatsapp.phone_number_id is required", e.ID)
			}
			if other, dup := phoneIDs[org.WhatsAppPhoneNumberID]; dup {
				return nil, fmt.Errorf("organizations %q and %q share WhatsApp number %s; each needs its own", other, e.ID, org.WhatsAppPhoneNumberID)
			}
			phoneIDs[org.WhatsAppPhoneNumberID] = e.ID
			if org.WhatsAppAccessToken, err = secret(e.ID, "whatsapp.access_token_env", e.WhatsApp.AccessTokenEnv, true); err != nil {
				return nil, err
			}
		}

		if e.Billing != nil {
			b := e.Billing
			bc := &BillingConfig{
				FreeDays:     b.FreeDays,
				Currency:     strings.ToUpper(strings.TrimSpace(b.Currency)),
				MonthlyLimit: b.MonthlyQuestionLimit,
				EmailDomain:  strings.TrimSpace(b.ReceiptEmailDomain),
			}
			if bc.Currency == "" {
				bc.Currency = org.Currency
			}
			switch {
			case org.Profile != "smartschool":
				return nil, fmt.Errorf("organization %q: billing is only for school parents (profile smartschool)", e.ID)
			case !org.HasWhatsApp():
				return nil, fmt.Errorf("organization %q: billing needs a whatsapp number", e.ID)
			case bc.FreeDays < 0 || bc.MonthlyLimit < 0:
				return nil, fmt.Errorf("organization %q: billing.free_days and billing.monthly_question_limit cannot be negative", e.ID)
			case bc.Currency == "":
				return nil, fmt.Errorf("organization %q: billing.currency is required", e.ID)
			case !strings.Contains(bc.EmailDomain, ".") || strings.ContainsAny(bc.EmailDomain, "@ "):
				return nil, fmt.Errorf("organization %q: billing.receipt_email_domain must be a domain such as example.com", e.ID)
			case len(b.Plans) == 0:
				return nil, fmt.Errorf("organization %q: billing.plans needs at least one plan", e.ID)
			}
			planIDs := map[string]bool{}
			for _, p := range b.Plans {
				plan := BillingPlan{ID: strings.TrimSpace(p.ID), Label: strings.TrimSpace(p.Label), Amount: p.Amount, Days: p.Days}
				if plan.ID == "" || plan.Label == "" || plan.Amount <= 0 || plan.Days <= 0 {
					return nil, fmt.Errorf("organization %q: each billing plan needs an id, a label, an amount and days above 0", e.ID)
				}
				if planIDs[plan.ID] {
					return nil, fmt.Errorf("organization %q: billing plan %q is defined twice", e.ID, plan.ID)
				}
				planIDs[plan.ID] = true
				bc.Plans = append(bc.Plans, plan)
			}
			if bc.PaystackSecretKey, err = secret(e.ID, "billing.paystack_secret_key_env", b.PaystackSecretKeyEnv, true); err != nil {
				return nil, err
			}
			org.Billing = bc
		}

		orgs = append(orgs, org)
	}

	return orgs, nil
}
