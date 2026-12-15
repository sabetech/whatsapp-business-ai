package datasource

import (
	"fmt"
	"regexp"
	"strings"
)

var collectionNamePattern = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// deniedCollections are never readable, even if allowlisted.
var deniedCollections = map[string]bool{
	"app_settings": true, // application configuration; may hold secrets
}

// Access decides which collections (tables) the agent may read. Names
// starting with "_" (PocketBase system collections) and deniedCollections
// are always denied. With an allowlist, only those collections are allowed.
// Adapters check every collection a query touches, including collections
// reached through relations.
type Access struct {
	allowed map[string]bool
	denied  map[string]bool
}

// NewAccess builds an Access from an optional allowlist and an optional
// extra denylist.
func NewAccess(allowed, denied []string) *Access {
	a := &Access{denied: map[string]bool{}}
	if len(allowed) > 0 {
		a.allowed = make(map[string]bool, len(allowed))
		for _, name := range allowed {
			a.allowed[name] = true
		}
	}
	for _, name := range denied {
		a.denied[name] = true
	}
	return a
}

// Allowed reports whether name may be read.
func (a *Access) Allowed(name string) bool {
	if !collectionNamePattern.MatchString(name) || strings.HasPrefix(name, "_") || deniedCollections[name] || a.denied[name] {
		return false
	}
	if a.allowed == nil {
		return true
	}
	return a.allowed[name]
}

// Check returns an error the model can act on if name may not be read.
func (a *Access) Check(name string) error {
	if name == "" {
		return fmt.Errorf("collection is required")
	}
	if !a.Allowed(name) {
		return fmt.Errorf("access to collection %q is not permitted; call list_collections to see available collections", name)
	}
	return nil
}

// sensitivePattern matches field names whose values must never reach the
// model: credentials, tokens and secrets, and national ID and bank account
// numbers.
var sensitivePattern = regexp.MustCompile(`(?i)(password|passwd|token|secret|api_?key|app_?key|saas_key|salt|verification_code|(^|_)otp($|_)|bank_account|account_no|ifsc|adhar|aadhaar|samagra|national_id|identification_no|biometric_device_data)`)

var sensitiveExact = map[string]bool{
	"email": true,
}

// IsSensitiveField reports whether a field is never returned or queried.
func IsSensitiveField(name string) bool {
	return sensitiveExact[name] || sensitivePattern.MatchString(name)
}

// Redact recursively removes sensitive fields from records.
func Redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if IsSensitiveField(lastSegment(k)) {
				delete(t, k)
				continue
			}
			Redact(val)
		}
	case []any:
		for _, item := range t {
			Redact(item)
		}
	case []map[string]any:
		for _, item := range t {
			Redact(item)
		}
	}
	return v
}

func lastSegment(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 {
		return path[i+1:]
	}
	return path
}
