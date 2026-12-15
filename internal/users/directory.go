// Package users looks up application users.
package users

import (
	"context"
	"errors"
	"fmt"

	"opk-whatsapp-ai/internal/phone"
	"opk-whatsapp-ai/internal/pocketbase"
)

// User is a person allowed to use the assistant, as found by phone number.
type User struct {
	ID    string
	Name  string
	Role  string
	Phone string

	// Kind is "" for a plain application user (PocketBase), or "staff" or
	// "parent" for a school.
	Kind string
	// StudentIDs are a parent's children: the only students a parent's
	// tools can read.
	StudentIDs []int64
}

// Kinds of user.
const (
	KindStaff  = "staff"
	KindParent = "parent"
)

// Finder resolves a WhatsApp number to a user. It returns (nil, nil) when
// no user matches and ErrAmbiguous when several unrelated users do.
type Finder interface {
	FindByPhone(ctx context.Context, number string) (*User, error)
}

// Directory finds users in the PocketBase users collection.
//
// It implements Finder.
type Directory struct {
	pb          *pocketbase.Client
	countryCode string
}

func NewDirectory(pb *pocketbase.Client, countryCode string) *Directory {
	return &Directory{pb: pb, countryCode: countryCode}
}

// ErrNotPermitted means the user was found but may not use the assistant
// (e.g. a school staff member whose role is not allowed).
var ErrNotPermitted = errors.New("user is not permitted to use the assistant")

// ErrAmbiguous is returned when several users share the same phone number.
var ErrAmbiguous = fmt.Errorf("phone number matches more than one user")

// FindByPhone returns the user whose phone field matches number, comparing
// normalized international forms. It returns (nil, nil) if no user matches.
func (d *Directory) FindByPhone(ctx context.Context, number string) (*User, error) {
	want := phone.Normalize(number, d.countryCode)
	if len(want) < 9 {
		return nil, nil
	}

	// Narrow the search on the last 9 digits (digits only, safe to inline),
	// then compare normalized numbers exactly.
	suffix := want[len(want)-9:]

	res, err := d.pb.ListRecords(ctx, "users", pocketbase.ListOptions{
		Filter:  "phone ~ '" + suffix + "'",
		Fields:  "id,name,role,phone",
		PerPage: 20,
	})
	if err != nil {
		return nil, fmt.Errorf("look up user by phone: %w", err)
	}

	var match *User
	for _, rec := range res.Items {
		p, _ := rec["phone"].(string)
		if phone.Normalize(p, d.countryCode) != want {
			continue
		}
		if match != nil {
			return nil, ErrAmbiguous
		}
		match = &User{
			ID:    asString(rec["id"]),
			Name:  asString(rec["name"]),
			Role:  asString(rec["role"]),
			Phone: p,
		}
	}
	return match, nil
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
