package db

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"gorm.io/gorm"
)

// TokenDigest is for high-entropy, randomly generated credentials, not passwords.
// Always hash input, even if it looks like a stored digest: a database value
// must never be usable as a bearer or enrollment token.
func TokenDigest(raw string) string {
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(raw))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Only fixed, internal column names are interpolated. Check the byte length as
// well as the text length so a NUL cannot hide appended data from SQLite GLOB.
func invalidTokenSQL(column string) string {
	return fmt.Sprintf(`(%[1]s IS NOT NULL AND %[1]s <> '' AND (
        typeof(%[1]s) <> 'text' OR length(%[1]s) <> 71 OR length(CAST(%[1]s AS BLOB)) <> 71
        OR substr(%[1]s, 1, 7) <> 'sha256:' OR substr(%[1]s, 8) GLOB '*[^0-9a-f]*'))`, column)
}

func migrateAgentTokens(database *gorm.DB) error {
	err := database.Transaction(func(tx *gorm.DB) error {
		// Keep the existing partial unique indexes, IDs and timestamps. Only
		// migration distinguishes digests from plaintext, never authentication.
		for _, column := range []string{"enroll_token", "agent_token"} {
			var legacy []struct{ ID, Token string }
			if err := tx.Table("agents").Select("id, " + column + " AS token").
				Where(column + " IS NULL OR " + invalidTokenSQL(column)).Scan(&legacy).Error; err != nil {
				return err
			}
			for _, row := range legacy {
				if err := tx.Model(&Agent{}).Where("id = ?", row.ID).
					UpdateColumn(column, TokenDigest(row.Token)).Error; err != nil {
					return err
				}
			}
		}
		// Guard raw SQL and map/UpdateColumn writes too, which bypass model hooks.
		for _, op := range []string{"INSERT", "UPDATE OF enroll_token, agent_token"} {
			name := "agents_digest_insert"
			if op != "INSERT" {
				name = "agents_digest_update"
			}
			sql := `CREATE TRIGGER IF NOT EXISTS ` + name + ` BEFORE ` + op + ` ON agents
                WHEN ` + invalidTokenSQL("NEW.enroll_token") + ` OR ` + invalidTokenSQL("NEW.agent_token") + `
                BEGIN SELECT RAISE(ABORT, 'agent credential must be a digest'); END`
			if err := tx.Exec(sql).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// secure_delete clears old cells. Flush those pages and discard old WAL
	// frames, including on restart after an interruption just after commit.
	var busy, frames, copied int
	if err := database.Raw("PRAGMA wal_checkpoint(TRUNCATE)").Row().Scan(&busy, &frames, &copied); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("agent credential migration checkpoint busy")
	}
	return nil
}
