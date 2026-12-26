package util

import "github.com/jackc/pgx/v5/pgtype"

func FormatUUID(u pgtype.UUID) string {
	return UUIDToString(u)
}

func ParseUUIDPtr(s string) *pgtype.UUID {
	u, err := ParseUUID(s)
	if err != nil {
		return nil
	}
	return &u
}
