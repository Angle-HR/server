-- +goose Up
-- +goose StatementBegin
-- An offer link carries a region and a secret, not the company. This finds the company from the hash of the secret, so
-- it has no tenant policy: it holds nothing but that hash and the company id.
CREATE TABLE hiring.app_offer_links (
    token_hash TEXT        PRIMARY KEY,
    tenant_id  UUID        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS hiring.app_offer_links;
-- +goose StatementEnd
