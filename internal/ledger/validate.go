package ledger

import (
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxIDLength = 255
	// 10 billion in a currency with cents. The system accounts add up the money of all players, so
	// one absurd request could otherwise bring them to the limit of a bigint and stop everyone.
	maxAmount = 1_000_000_000_000
)

// Every supported currency has its own system accounts, created by a migration.
var currencies = []string{"EUR", "USD"}

// ValidateCurrency accepts only the supported ISO 4217 codes, in capital letters.
func ValidateCurrency(currency string) error {
	if !slices.Contains(currencies, currency) {
		return &ValidationError{"currency", "must be one of " + strings.Join(currencies, ", ")}
	}
	return nil
}

// ValidateID checks an id that comes from the caller, such as a player id or an idempotency key.
func ValidateID(field, id string) error {
	switch {
	case id == "":
		return &ValidationError{field, "is required"}
	case len(id) > maxIDLength:
		return &ValidationError{field, "is too long"}
	case !utf8.ValidString(id) || strings.ContainsRune(id, 0): // PostgreSQL cannot store these
		return &ValidationError{field, "is not valid text"}
	}
	return nil
}
