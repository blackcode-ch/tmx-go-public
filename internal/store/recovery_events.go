package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/blackcode-ch/tmx-go/internal/runner"
)

// RecoveryEnvelope implements Unsticker v1, SHA-256
// de92ed289772fa582fb1f7900dae18532d071896a6a6815fc8fd7af88fdeac88.
type RecoveryEnvelope struct {
	SchemaVersion     int                   `json:"schema_version"`
	Kind              runner.EventKind      `json:"kind"`
	NodeID            string                `json:"node_id"`
	SeatID            string                `json:"seat_id"`
	ProcessGeneration string                `json:"process_generation"`
	SessionID         string                `json:"session_id"`
	TurnID            string                `json:"turn_id,omitempty"`
	DeliveryID        string                `json:"delivery_id,omitempty"`
	Sequence          uint64                `json:"sequence"`
	AtUTC             time.Time             `json:"at_utc"`
	Detail            runner.RecoveryDetail `json:"detail"`
}

type RecoveryRecord struct {
	Envelope  RecoveryEnvelope `json:"envelope"`
	Rejection string           `json:"rejection,omitempty"`
}

func (s *Store) ensureRecoverySchema() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS recovery_generations (
	seat_id TEXT PRIMARY KEY,
	generation INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS recovery_events (
	seat_id TEXT NOT NULL,
	sequence INTEGER NOT NULL,
	kind TEXT NOT NULL,
	receipt_id TEXT NOT NULL,
	rejection TEXT NOT NULL,
	envelope BLOB NOT NULL,
	PRIMARY KEY(seat_id, sequence)
);
CREATE UNIQUE INDEX IF NOT EXISTS recovery_admission_receipt
ON recovery_events(seat_id, receipt_id)
WHERE kind='input_accepted' AND rejection='';
CREATE UNIQUE INDEX IF NOT EXISTS recovery_result_receipt
ON recovery_events(seat_id, receipt_id)
WHERE kind='result' AND rejection='' AND receipt_id<>'';
`)
	return err
}

func (s *Store) NextRecoveryGeneration(seat string) (string, error) {
	var generation int64
	if err := s.db.QueryRow(`INSERT INTO recovery_generations(seat_id,generation) VALUES (?,1)
		ON CONFLICT(seat_id) DO UPDATE SET generation=generation+1 RETURNING generation`, seat).Scan(&generation); err != nil {
		return "", err
	}
	return strconv.FormatInt(generation, 10), nil
}

// AppendRecoveryRecord assigns the next seat sequence and commits before the
// caller can publish the envelope. A replay of a committed admission is folded
// into the original receipt. Rejections are retained separately from acceptance.
func (s *Store) AppendRecoveryRecord(record *RecoveryRecord) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	e := &record.Envelope
	if (e.Kind == runner.EvInputAccepted || e.Kind == runner.EvResult) && record.Rejection == "" && e.Detail.ReceiptID != "" {
		var raw []byte
		err := tx.QueryRow(`SELECT envelope FROM recovery_events WHERE seat_id=? AND receipt_id=? AND kind=? AND rejection=''`,
			e.SeatID, e.Detail.ReceiptID, e.Kind).Scan(&raw)
		if err == nil {
			var old RecoveryEnvelope
			if err := json.Unmarshal(raw, &old); err != nil {
				return false, err
			}
			if old.TurnID != e.TurnID || old.DeliveryID != e.DeliveryID {
				return false, fmt.Errorf("admission receipt is bound to a different turn or delivery")
			}
			return false, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(sequence),0)+1 FROM recovery_events WHERE seat_id=?`, e.SeatID).Scan(&e.Sequence); err != nil {
		return false, err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO recovery_events(seat_id,sequence,kind,receipt_id,rejection,envelope) VALUES (?,?,?,?,?,?)`,
		e.SeatID, e.Sequence, e.Kind, e.Detail.ReceiptID, record.Rejection, raw); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func (s *Store) RecoveryRecords(seat string, after uint64, limit int) ([]RecoveryRecord, error) {
	rows, err := s.db.Query(`SELECT envelope,rejection FROM recovery_events WHERE seat_id=? AND sequence>? ORDER BY sequence LIMIT ?`, seat, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RecoveryRecord, 0)
	for rows.Next() {
		var record RecoveryRecord
		var raw []byte
		if err := rows.Scan(&raw, &record.Rejection); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &record.Envelope); err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}
