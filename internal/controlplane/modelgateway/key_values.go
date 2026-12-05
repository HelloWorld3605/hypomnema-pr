package modelgateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kl3inIT/hypomnema/internal/controlplane/bearertoken"
	"github.com/kl3inIT/hypomnema/internal/controlplane/modelgateway/internal/store"
	"github.com/kl3inIT/hypomnema/internal/controlplane/vault"
)

// KeyUpdate changes only the fields supplied. A non-nil empty model list means every model;
// a non-nil empty endpoint list means chat only, and [AllEndpoints] means every kind.
type KeyUpdate struct {
	Name      *string
	Models    []string
	Endpoints []Endpoint
	// Accounts are the only accounts the key may use (issue #1277); [AllAccounts] is every account again, nil
	// leaves them.
	Accounts []string
	// SearchOrder is the key's own web search order (issue #1277); a non-nil empty one is the global order again,
	// nil leaves it.
	SearchOrder []string
	// Policy fields: when Set* is true, the corresponding field is set (or cleared if nil).
	SetExpiresAt  bool
	ExpiresAt     *time.Time
	SetRPMLimit   bool
	RPMLimit      *int64
	SetTPMLimit   bool
	TPMLimit      *int64
	SetTokenQuota bool
	TokenQuota    *int64
}

// AllEndpoints resets an owner key's endpoint access to every kind, including future kinds.
const AllEndpoints Endpoint = "*"

// UpdateKey edits an active owner-made key without replacing its value or id.
func (s *Service) UpdateKey(ctx context.Context, id string, change KeyUpdate) (Key, error) {
	params := store.UpdateGatewayKeyParams{ID: id}
	if change.Name != nil {
		if !keyNamePattern.MatchString(*change.Name) {
			return Key{}, fmt.Errorf("%w: a key's name is lowercase letters, digits and dashes", ErrInvalid)
		}

		params.Name = sql.NullString{String: *change.Name, Valid: true}
	}

	endpoints := change.Endpoints
	if len(endpoints) == 1 && endpoints[0] == AllEndpoints {
		endpoints = nil
	}

	if err := validateKeyAccess(change.Models, endpoints); err != nil {
		return Key{}, err
	}

	if err := validateRouting(change.Accounts, change.SearchOrder); err != nil {
		return Key{}, err
	}

	if err := validateKeyPolicy(KeyPolicy{
		RPMLimit: change.RPMLimit, TPMLimit: change.TPMLimit, TokenQuota: change.TokenQuota,
	}); err != nil {
		return Key{}, err
	}

	if change.Models != nil {
		models := change.Models
		if len(models) == 0 {
			models = []string{AllModels}
		}

		encoded, err := json.Marshal(models)
		if err != nil {
			return Key{}, fmt.Errorf("encoding the key's models: %w", err)
		}

		params.Models = sql.NullString{String: string(encoded), Valid: true}
	}

	kinds, err := keyEndpointsJSON(endpoints)
	if err != nil {
		return Key{}, err
	}
	params.Endpoints = kinds
	params.SetEndpoints = change.Endpoints != nil
	params.SetExpiresAt = change.SetExpiresAt
	params.ExpiresAt = nullTimeMs(change.ExpiresAt)
	params.SetRpmLimit = change.SetRPMLimit
	params.RpmLimit = nullInt64(change.RPMLimit)
	params.SetTpmLimit = change.SetTPMLimit
	params.TpmLimit = nullInt64(change.TPMLimit)
	params.SetTokenQuota = change.SetTokenQuota
	params.TokenQuota = nullInt64(change.TokenQuota)

	var updated Key

	err = s.write(ctx, func(q *store.Queries, _ int64) error {
		if _, err := liveOwnerKey(ctx, q, id); err != nil {
			return err
		}

		row, err := q.UpdateGatewayKey(ctx, params)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: key name %q is taken", ErrConflict, params.Name.String)
		}
		if err != nil {
			return fmt.Errorf("updating key %s: %w", id, err)
		}

		if change.Accounts != nil {
			if err := setAccounts(ctx, q, id, change.Accounts); err != nil {
				return err
			}

			row.OwnAccounts = boolInt(!slices.Equal(change.Accounts, []string{AllAccounts}))
		}

		if change.SearchOrder != nil {
			if err := setSearchOrder(ctx, q, id, change.SearchOrder); err != nil {
				return err
			}
		}

		updated, err = keyFromRow(row)
		if err != nil {
			return err
		}

		if updated, err = withRouting(ctx, q, updated, row.OwnAccounts == 1); err != nil {
			return err
		}

		lastUsed, err := q.GatewayKeyLastUsed(ctx, id)
		switch {
		case err == nil:
			updated.LastUsedAt = usedLater(updated.LastUsedAt, time.UnixMilli(lastUsed).UTC())
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("reading when key %s was last used: %w", id, err)
		}

		return nil
	})

	return updated, err
}

// RotateKey generates a new gateway secret in place for an active owner-made key, preserving its id, name, scopes,
// policies, and usage history (learned from 9router-go internal/handlers/dashboard/apikeys.go).
func (s *Service) RotateKey(ctx context.Context, id string) (Key, string, error) {
	secret, err := bearertoken.Generate(bearertoken.Gateway)
	if err != nil {
		return Key{}, "", err
	}

	var rotated Key

	err = s.writeTx(ctx, func(tx *sql.Tx, now int64) error {
		q := store.New(tx)

		row, err := liveOwnerKey(ctx, q, id)
		if err != nil {
			return err
		}

		var secretVersionID sql.NullString
		var maskedValue string

		if s.keyVault != nil {
			secretName := strings.ReplaceAll(id, "_", "-")
			var versionID string
			if row.SecretVersionID.Valid {
				versionID, err = s.keyVault.RotateTx(ctx, tx, secretName, vault.Payload{vault.KeyValue: secret}, now)
			} else {
				versionID, err = s.keyVault.CreateTx(ctx, tx, vault.NewSecret{
					Name: secretName, Kind: vault.KindGeneric,
					Payload: vault.Payload{vault.KeyValue: secret},
				}, now)
			}
			switch {
			case err == nil:
				secretVersionID = sql.NullString{String: versionID, Valid: true}
				maskedValue = maskSecret(secret)
			case errors.Is(err, vault.ErrNotConfigured):
			default:
				return keyVaultError(err)
			}
		}

		updatedRow, err := q.RotateGatewayKey(ctx, store.RotateGatewayKeyParams{
			KeyHash:         bearertoken.Hash(secret),
			KeyPrefix:       secret[:keyPrefixLength],
			SecretVersionID: secretVersionID,
			MaskedValue:     maskedValue,
			ID:              id,
		})
		if err != nil {
			return fmt.Errorf("rotating key %s: %w", id, err)
		}

		if row.SecretVersionID.Valid && !secretVersionID.Valid {
			if err := vault.DeleteByVersionTx(ctx, tx, row.SecretVersionID.String); err != nil {
				return fmt.Errorf("removing old secret for key %s: %w", id, err)
			}
		}

		rotated, err = keyFromRow(updatedRow)
		if err != nil {
			return err
		}

		if rotated, err = withRouting(ctx, q, rotated, updatedRow.OwnAccounts == 1); err != nil {
			return err
		}

		lastUsed, err := q.GatewayKeyLastUsed(ctx, id)
		switch {
		case err == nil:
			rotated.LastUsedAt = usedLater(rotated.LastUsedAt, time.UnixMilli(lastUsed).UTC())
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("reading when key %s was last used: %w", id, err)
		}

		return nil
	})
	if err != nil {
		return Key{}, "", err
	}

	return rotated, secret, nil
}

// ResetKeyQuota advances an active owner-made key's quota_reset_at watermark to now without deleting historical
// usage rows (learned from 9router-go internal/handlers/dashboard/apikeys.go).
func (s *Service) ResetKeyQuota(ctx context.Context, id string) (Key, error) {
	var updated Key

	err := s.write(ctx, func(q *store.Queries, now int64) error {
		if _, err := liveOwnerKey(ctx, q, id); err != nil {
			return err
		}

		row, err := q.ResetGatewayKeyQuota(ctx, store.ResetGatewayKeyQuotaParams{Now: at(now), ID: id})
		if err != nil {
			return fmt.Errorf("resetting quota for key %s: %w", id, err)
		}

		updated, err = keyFromRow(row)
		if err != nil {
			return err
		}

		if updated, err = withRouting(ctx, q, updated, row.OwnAccounts == 1); err != nil {
			return err
		}

		lastUsed, err := q.GatewayKeyLastUsed(ctx, id)
		switch {
		case err == nil:
			updated.LastUsedAt = usedLater(updated.LastUsedAt, time.UnixMilli(lastUsed).UTC())
		case !errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("reading when key %s was last used: %w", id, err)
		}

		return nil
	})

	return updated, err
}

// KeyValue opens the stored value of an active owner-made key, if it has one.
func (s *Service) KeyValue(ctx context.Context, id string) (string, error) {
	row, err := liveOwnerKey(ctx, s.read(), id)
	if err != nil {
		return "", err
	}
	if !row.SecretVersionID.Valid {
		return "", fmt.Errorf("%w: this gateway key has no stored value", ErrNotFound)
	}
	if s.keyVault == nil {
		return "", keyVaultError(vault.ErrNotConfigured)
	}

	opened, err := s.keyVault.OpenVersion(ctx, row.SecretVersionID.String)
	if err != nil {
		return "", keyVaultError(err)
	}

	value := opened.Payload[vault.KeyValue]
	if bearertoken.Hash(value) != row.KeyHash {
		return "", fmt.Errorf("gateway key %s: %w", id, vault.ErrTampered)
	}

	return value, nil
}

func keyVaultError(err error) error {
	switch {
	case errors.Is(err, vault.ErrNotConfigured), errors.Is(err, vault.ErrKeyUnknown):
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	case errors.Is(err, vault.ErrNotFound):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	default:
		return err
	}
}

func liveOwnerKey(ctx context.Context, q *store.Queries, id string) (store.GatewayKey, error) {
	row, err := q.GetLiveOwnerGatewayKey(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return row, fmt.Errorf("%w: gateway key %s", ErrNotFound, id)
	}
	if err != nil {
		return row, fmt.Errorf("reading gateway key %s: %w", id, err)
	}

	return row, nil
}
