-- Uploaded offer contracts (offer contracts, step 2). A person uploads a PDF or a Word file to a draft offer; it is
-- scanned, a Word file is made into a PDF, and only the PDF is kept, in the regional bucket. The row lives under the
-- application, not the offer: when a draft is thrown away and its object cannot be deleted, retention still finds it.

-- +goose Up
-- +goose StatementBegin
CREATE TABLE hiring.app_offer_files (
    id             UUID        PRIMARY KEY,
    tenant_id      UUID        NOT NULL,
    application_id UUID        NOT NULL REFERENCES hiring.applications (id) ON DELETE CASCADE,
    offer_id       UUID        REFERENCES hiring.app_offers (id) ON DELETE SET NULL,
    uploaded_by    UUID,
    filename       TEXT        NOT NULL,
    size           BIGINT      NOT NULL,
    pages          INT         NOT NULL,
    sha256         TEXT        NOT NULL,
    object_key     TEXT        NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT app_offer_files_filename_check CHECK (char_length(filename) BETWEEN 1 AND 150),
    CONSTRAINT app_offer_files_size_check CHECK (size > 0),
    CONSTRAINT app_offer_files_pages_check CHECK (pages > 0)
);
CREATE INDEX app_offer_files_offer_idx ON hiring.app_offer_files (offer_id) WHERE offer_id IS NOT NULL;
CREATE INDEX app_offer_files_application_idx ON hiring.app_offer_files (tenant_id, application_id);

ALTER TABLE hiring.app_offer_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE hiring.app_offer_files FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation ON hiring.app_offer_files;
CREATE POLICY tenant_isolation ON hiring.app_offer_files
    USING (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = nullif(current_setting('app.tenant_id', true), '')::uuid);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS hiring.app_offer_files;
-- +goose StatementEnd
