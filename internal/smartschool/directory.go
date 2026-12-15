package smartschool

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"opk-whatsapp-ai/internal/phone"
	"opk-whatsapp-ai/internal/users"
)

// Directory finds who is messaging from a phone number: an active staff
// member with an allowed role, or a parent (the guardian, father or mother
// number on one or more active students). Staff access wins when a number
// is both. It implements users.Finder.
type Directory struct {
	db          *sql.DB
	countryCode string
	// staffRoles are the Smart School role names (lowercased) whose staff
	// may use the assistant. Empty: no staff.
	staffRoles map[string]bool
}

// NewDirectory creates a directory. staffRoles lists the role names (as in
// Smart School's roles table, e.g. "Admin", "Teacher") allowed to use the
// assistant.
func NewDirectory(db *sql.DB, countryCode string, staffRoles []string) *Directory {
	roles := map[string]bool{}
	for _, r := range staffRoles {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			roles[r] = true
		}
	}
	return &Directory{db: db, countryCode: countryCode, staffRoles: roles}
}

// digitsOnly is a SQL expression stripping common separators from a phone
// column, so the stored "024 123-4567" matches by suffix.
func digitsOnly(col string) string {
	return "REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(COALESCE(" + col + ",''),' ',''),'-',''),'+',''),'(',''),')',''),'.','')"
}

func (d *Directory) FindByPhone(ctx context.Context, number string) (*users.User, error) {
	want := phone.Normalize(number, d.countryCode)
	if len(want) < 9 {
		return nil, nil
	}
	// Narrow on the last 9 digits in SQL, then compare normalized numbers
	// exactly in Go.
	like := "%" + want[len(want)-9:]

	staff, err := d.findStaff(ctx, want, like)
	if err != nil || staff != nil {
		return staff, err
	}
	return d.findParent(ctx, want, like)
}

func (d *Directory) findStaff(ctx context.Context, want, like string) (*users.User, error) {
	if len(d.staffRoles) == 0 {
		return nil, nil
	}

	rows, err := d.db.QueryContext(ctx, `
		SELECT st.id, st.name, st.surname, st.contact_no, COALESCE(r.name, '')
		FROM staff st
		LEFT JOIN staff_roles sr ON sr.staff_id = st.id
		LEFT JOIN roles r ON r.id = sr.role_id
		WHERE st.is_active = 1 AND `+digitsOnly("st.contact_no")+` LIKE ?`, like)
	if err != nil {
		return nil, fmt.Errorf("look up staff by phone: %w", err)
	}
	defer rows.Close()

	var match *users.User
	for rows.Next() {
		var id int64
		var name, surname, contact sql.NullString
		var role string
		if err := rows.Scan(&id, &name, &surname, &contact, &role); err != nil {
			return nil, err
		}
		if phone.Normalize(contact.String, d.countryCode) != want || !d.staffRoles[strings.ToLower(role)] {
			continue
		}
		uid := "staff:" + strconv.FormatInt(id, 10)
		if match != nil && match.ID != uid {
			return nil, users.ErrAmbiguous // two staff share the number
		}
		match = &users.User{
			ID:    uid,
			Name:  fullName(name.String, surname.String),
			Role:  role,
			Phone: contact.String,
			Kind:  users.KindStaff,
		}
	}
	return match, rows.Err()
}

func (d *Directory) findParent(ctx context.Context, want, like string) (*users.User, error) {
	rows, err := d.db.QueryContext(ctx, `
		SELECT id, guardian_phone, guardian_name, father_phone, father_name, mother_phone, mother_name
		FROM students
		WHERE is_active = 'yes' AND (`+digitsOnly("guardian_phone")+` LIKE ? OR `+
		digitsOnly("father_phone")+` LIKE ? OR `+digitsOnly("mother_phone")+` LIKE ?)
		ORDER BY id`, like, like, like)
	if err != nil {
		return nil, fmt.Errorf("look up parent by phone: %w", err)
	}
	defer rows.Close()

	var (
		ids   []int64
		name  string
		match string
	)
	for rows.Next() {
		var id int64
		var gp, gn, fp, fn, mp, mn sql.NullString
		if err := rows.Scan(&id, &gp, &gn, &fp, &fn, &mp, &mn); err != nil {
			return nil, err
		}
		found := false
		for _, c := range []struct{ phone, name sql.NullString }{{gp, gn}, {fp, fn}, {mp, mn}} {
			if phone.Normalize(c.phone.String, d.countryCode) == want {
				found = true
				if name == "" {
					name, match = strings.TrimSpace(c.name.String), c.phone.String
				}
			}
		}
		if found {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}

	return &users.User{
		ID:         "parent:" + want,
		Name:       name,
		Role:       "parent",
		Phone:      match,
		Kind:       users.KindParent,
		StudentIDs: ids,
	}, nil
}
