-- name: UpsertWallet :one
INSERT INTO billing.wallets (user_uid, balance_cents)
VALUES ($1, $2)
ON CONFLICT (user_uid) DO UPDATE SET balance_cents = billing.wallets.balance_cents + EXCLUDED.balance_cents, updated_at = NOW()
RETURNING *;

-- name: DeductWalletBalance :one
UPDATE billing.wallets
SET balance_cents = balance_cents - $2,
    updated_at = NOW()
WHERE user_uid = $1 AND balance_cents >= $2
RETURNING *;

-- name: InsertGiftLedger :one
INSERT INTO billing.gift_ledgers (
    ledger_id, idempotency_key, room_id, sender_uid, receiver_uid, gift_id, quantity, total_cents
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (idempotency_key) DO NOTHING
RETURNING *;

-- name: ListRoomGiftLedgers :many
SELECT * FROM billing.gift_ledgers
WHERE room_id = $1
ORDER BY created_at DESC
LIMIT $2;
