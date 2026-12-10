-- Encrypted check credentials (AES-256-GCM, bound to the check id). The key is never in the database.
ALTER TABLE check_def ADD COLUMN secret_enc bytea;
