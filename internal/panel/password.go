package panel

import (
	"github.com/danielgtmn/ownpanel/internal/passwd"
)

// Password length of panel users, in characters (sesam is configured with
// the same bounds; checking here first keeps the panel's wording).
const (
	minPasswordLen = passwd.MinLength
	maxPasswordLen = passwd.MaxLength
)

// validatePassword applies the rules for new passwords.
func validatePassword(pw string) error {
	if err := passwd.CheckNew(pw); err != nil {
		return errorf(Invalid, "%s", err.Error())
	}
	return nil
}
