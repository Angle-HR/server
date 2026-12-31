-- Offers as contracts, step 1: a draft can be saved before its contract is set up, and keeps the offer's terms, the
-- contract with the fields put on it, and who works on it.
--
--   hiring.app_offers.details   the terms as they were entered: job title, department, contract type, dates, pay
--   hiring.app_offers.document  the contract: its words and the fields on them. NULL until it is set up, and for an
--                               offer of words alone. app_offers.body always holds the same words.
--   hiring.app_offers.collaborator_ids  the people working on the offer. It gives them no access.
--   hiring.app_offers.sent_to   the address the offer was last sent to
--   hiring.app_offer_templates.visibility  everyone, or only the person who made it (as app_email_templates)
--   hiring.app_offer_templates.uses, last_used_at  how many offers made from it were sent, and when the last one was
--
-- A template may now be as long as an offer: the service always allowed 30000 characters, the table only 20000.

-- +goose Up
-- +goose StatementBegin
ALTER TABLE hiring.app_offers
    ADD COLUMN details JSONB,
    ADD COLUMN document JSONB,
    ADD COLUMN collaborator_ids UUID[] NOT NULL DEFAULT '{}',
    ADD COLUMN sent_to TEXT NOT NULL DEFAULT '',
    ADD CONSTRAINT app_offers_collaborators_check CHECK (cardinality(collaborator_ids) <= 20),
    DROP CONSTRAINT app_offers_body_check,
    -- Only a draft can be without words, or one withdrawn before it had any.
    ADD CONSTRAINT app_offers_body_check CHECK (char_length(body) <= 30000
        AND (char_length(btrim(body)) > 0 OR status IN ('draft', 'withdrawn')));

ALTER TABLE hiring.app_offer_templates
    ADD COLUMN visibility TEXT NOT NULL DEFAULT 'everyone',
    ADD COLUMN uses INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN last_used_at TIMESTAMPTZ,
    ADD CONSTRAINT app_offer_templates_visibility_check
        CHECK (visibility = 'everyone' OR (visibility = 'me' AND created_by IS NOT NULL)),
    DROP CONSTRAINT app_offer_templates_body_check,
    ADD CONSTRAINT app_offer_templates_body_check CHECK (char_length(btrim(body)) BETWEEN 1 AND 30000);
-- A name is unique among the team's templates, and among a person's own (see 000032).
DROP INDEX hiring.app_offer_templates_name_idx;
CREATE UNIQUE INDEX app_offer_templates_name_idx ON hiring.app_offer_templates (tenant_id, lower(name))
    WHERE visibility = 'everyone';
CREATE UNIQUE INDEX app_offer_templates_own_name_idx ON hiring.app_offer_templates (tenant_id, created_by, lower(name))
    WHERE visibility = 'me';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Without visibility every template is the team's again. Private ones are renamed, as their names may be taken. An
-- offer without words has nothing in it that the older version can keep.
DO $$
DECLARE
    org UUID;
BEGIN
    FOR org IN SELECT id FROM accounts.organizations LOOP
        PERFORM set_config('app.tenant_id', org::text, true);
        UPDATE hiring.app_offer_templates SET name = left(name, 50) || ' ' || left(id::text, 8) WHERE tenant_id = org AND visibility = 'me';
        DELETE FROM hiring.app_offers WHERE tenant_id = org AND char_length(btrim(body)) = 0;
    END LOOP;
    PERFORM set_config('app.tenant_id', '', true);
END $$;
DROP INDEX IF EXISTS hiring.app_offer_templates_own_name_idx;
DROP INDEX IF EXISTS hiring.app_offer_templates_name_idx;
CREATE UNIQUE INDEX app_offer_templates_name_idx ON hiring.app_offer_templates (tenant_id, lower(name));
-- NOT VALID: templates longer than 20000 characters stay as they are.
ALTER TABLE hiring.app_offer_templates
    DROP CONSTRAINT IF EXISTS app_offer_templates_body_check,
    ADD CONSTRAINT app_offer_templates_body_check CHECK (char_length(btrim(body)) BETWEEN 1 AND 20000) NOT VALID,
    DROP CONSTRAINT IF EXISTS app_offer_templates_visibility_check,
    DROP COLUMN IF EXISTS last_used_at,
    DROP COLUMN IF EXISTS uses,
    DROP COLUMN IF EXISTS visibility;

ALTER TABLE hiring.app_offers
    DROP CONSTRAINT IF EXISTS app_offers_body_check,
    ADD CONSTRAINT app_offers_body_check CHECK (char_length(btrim(body)) BETWEEN 1 AND 30000),
    DROP CONSTRAINT IF EXISTS app_offers_collaborators_check,
    DROP COLUMN IF EXISTS sent_to,
    DROP COLUMN IF EXISTS collaborator_ids,
    DROP COLUMN IF EXISTS document,
    DROP COLUMN IF EXISTS details;
-- +goose StatementEnd
