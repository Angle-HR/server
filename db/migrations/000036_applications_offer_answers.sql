-- What a candidate puts on a contract (offer contracts, step 4).
--
--   hiring.app_offers.candidate_values  what they put in each of their fields, by field id: words, a date, true, or a
--                                       signature as an image's data URL. NULL until they sign.
--   hiring.app_offers.decline_message   what they wrote when they declined, beside the reason they chose
--
-- A contract that is an uploaded file has no words, so a sent offer can now be without them.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE hiring.app_offers
    ADD COLUMN candidate_values JSONB,
    ADD COLUMN decline_message TEXT NOT NULL DEFAULT '',
    ADD CONSTRAINT app_offers_decline_message_check CHECK (char_length(decline_message) <= 1000),
    DROP CONSTRAINT app_offers_body_check,
    ADD CONSTRAINT app_offers_body_check CHECK (char_length(body) <= 30000
        AND (char_length(btrim(body)) > 0 OR status IN ('draft', 'withdrawn')
             OR COALESCE(document ->> 'source', '') = 'upload'));
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- NOT VALID: contracts from a file that were sent stay as they are.
ALTER TABLE hiring.app_offers
    DROP CONSTRAINT IF EXISTS app_offers_body_check,
    ADD CONSTRAINT app_offers_body_check CHECK (char_length(body) <= 30000
        AND (char_length(btrim(body)) > 0 OR status IN ('draft', 'withdrawn'))) NOT VALID,
    DROP CONSTRAINT IF EXISTS app_offers_decline_message_check,
    DROP COLUMN IF EXISTS decline_message,
    DROP COLUMN IF EXISTS candidate_values;
-- +goose StatementEnd
