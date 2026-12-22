package backups

import (
	"fmt"

	"filippo.io/age"
	"filippo.io/age/agessh"
)

// Newer versions of age mark both of these parsers as deprecated: a quantum
// computer could one day open what is encrypted to such keys. The backup
// key's recipient is one of them, and so are the recipients people give an
// export, so they are still read, and only here.
//
//lint:file-ignore SA1019 the backup key and people's own keys are of the kinds age now calls deprecated

// ageRecipient reads an age recipient, such as the backup key's.
func ageRecipient(s string) (age.Recipient, error) {
	return age.ParseX25519Recipient(s)
}

// recipientOf reads a recipient an export's secrets can be encrypted to: an
// age recipient or an SSH public key.
func recipientOf(s string) (age.Recipient, error) {
	if r, err := ageRecipient(s); err == nil {
		return r, nil
	}
	r, err := agessh.ParseRecipient(s)
	if err != nil {
		return nil, fmt.Errorf("%q isn't an age recipient or an SSH public key", s)
	}
	return r, nil
}
