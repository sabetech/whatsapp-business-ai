package app

import (
	"crypto/subtle"
	"fmt"
)

// Registry holds every organization and finds the one a request belongs to.
type Registry struct {
	orgs    []*Org
	byID    map[string]*Org
	byPhone map[string]*Org
}

// NewRegistry indexes orgs, rejecting duplicate IDs, WhatsApp numbers and
// chat API keys.
func NewRegistry(orgs []*Org) (*Registry, error) {
	r := &Registry{
		byID:    map[string]*Org{},
		byPhone: map[string]*Org{},
	}
	keys := map[string]string{}

	for _, o := range orgs {
		if _, dup := r.byID[o.ID]; dup {
			return nil, fmt.Errorf("organization %q registered twice", o.ID)
		}
		r.byID[o.ID] = o

		if o.PhoneNumberID != "" {
			if other, dup := r.byPhone[o.PhoneNumberID]; dup {
				return nil, fmt.Errorf("organizations %q and %q share WhatsApp number %s", other.ID, o.ID, o.PhoneNumberID)
			}
			r.byPhone[o.PhoneNumberID] = o
		}

		if o.ChatAPIKey != "" {
			if other, dup := keys[o.ChatAPIKey]; dup {
				return nil, fmt.Errorf("organizations %q and %q share a chat API key", other, o.ID)
			}
			keys[o.ChatAPIKey] = o.ID
		}

		r.orgs = append(r.orgs, o)
	}
	return r, nil
}

// All returns every organization, in configuration order.
func (r *Registry) All() []*Org { return r.orgs }

// Get returns the organization with the given ID, or nil.
func (r *Registry) Get(id string) *Org { return r.byID[id] }

// ByPhoneNumberID returns the organization owning the WhatsApp business
// number, or nil.
func (r *Registry) ByPhoneNumberID(id string) *Org {
	if id == "" {
		return nil
	}
	return r.byPhone[id]
}

// ByChatKey returns the organization whose chat API key is key, or nil.
// Every key is compared in constant time so timing reveals nothing.
func (r *Registry) ByChatKey(key string) *Org {
	if key == "" {
		return nil
	}
	var match *Org
	for _, o := range r.orgs {
		if o.ChatAPIKey == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(key), []byte(o.ChatAPIKey)) == 1 {
			match = o
		}
	}
	return match
}
