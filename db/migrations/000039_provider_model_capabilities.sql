-- +goose Up

-- IMM-2718: what each (provider, model) takes as input, detected from the
-- provider rather than set by hand. images and pdfs are 'yes', 'no' or
-- 'unknown'; a row exists only once something is known. source says where
-- the answer came from: 'detected' (the provider's own report) or 'error'
-- (a capability error seen on a turn, IMM-2719). providers.inline_attachments
-- stays, as the override used only while a model is 'unknown'.
CREATE TABLE provider_model_capabilities (
    provider_id uuid NOT NULL REFERENCES providers (id) ON DELETE CASCADE,
    model       text NOT NULL,
    images      text NOT NULL CHECK (images IN ('yes', 'no', 'unknown')),
    pdfs        text NOT NULL CHECK (pdfs IN ('yes', 'no', 'unknown')),
    source      text NOT NULL CHECK (source IN ('detected', 'error')),
    detected_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (provider_id, model)
);

-- +goose Down

DROP TABLE provider_model_capabilities;
