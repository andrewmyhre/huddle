-- +goose Up

-- IMM-2560: the harness lab is gone from the app. Its three tables held only
-- lab runs, their events and prompts, and nothing else references them
-- (lab_run_events and lab_run_prompts hang off lab_runs). Prod and dev data
-- are disposable, so the rows are dropped with the tables. The HarnessLab: Run
-- permission is left in the seeded policy.
DROP TABLE lab_run_events;
DROP TABLE lab_run_prompts;
DROP TABLE lab_runs;

-- +goose Down

CREATE TABLE lab_run_events (
    run_id uuid NOT NULL,
    seq bigint NOT NULL,
    received_at timestamp with time zone NOT NULL,
    kind text NOT NULL,
    event jsonb NOT NULL
);

CREATE TABLE lab_run_prompts (
    run_id uuid NOT NULL,
    n integer NOT NULL,
    prompt_id text NOT NULL,
    prompt text NOT NULL,
    sent_at timestamp with time zone NOT NULL,
    turn_id text DEFAULT ''::text NOT NULL,
    completed_at timestamp with time zone,
    success boolean,
    CONSTRAINT lab_run_prompts_n_check CHECK ((n >= 1))
);

CREATE TABLE lab_runs (
    id uuid NOT NULL,
    comparison_id uuid NOT NULL,
    created_by text NOT NULL,
    harness_kind text NOT NULL,
    provider_id uuid,
    provider_name text NOT NULL,
    model text NOT NULL,
    prompt text NOT NULL,
    status text DEFAULT 'running'::text NOT NULL,
    summary jsonb,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    max_tool_calls_per_turn integer DEFAULT 50 NOT NULL,
    max_turns integer DEFAULT 20 NOT NULL,
    max_provider_errors integer DEFAULT 5 NOT NULL,
    organization_id uuid NOT NULL,
    CONSTRAINT lab_runs_max_provider_errors_check CHECK (((max_provider_errors >= 1) AND (max_provider_errors <= 50))),
    CONSTRAINT lab_runs_max_tool_calls_per_turn_check CHECK (((max_tool_calls_per_turn >= 1) AND (max_tool_calls_per_turn <= 200))),
    CONSTRAINT lab_runs_max_turns_check CHECK ((max_turns >= 1)),
    CONSTRAINT lab_runs_status_check CHECK ((status = ANY (ARRAY['running'::text, 'succeeded'::text, 'failed'::text, 'interrupted'::text, 'stopped'::text])))
);

ALTER TABLE lab_run_events
    ADD CONSTRAINT lab_run_events_pkey PRIMARY KEY (run_id, seq);

ALTER TABLE lab_run_prompts
    ADD CONSTRAINT lab_run_prompts_pkey PRIMARY KEY (run_id, n);

ALTER TABLE lab_runs
    ADD CONSTRAINT lab_runs_pkey PRIMARY KEY (id);

CREATE INDEX lab_runs_comparison_id ON lab_runs USING btree (comparison_id);

CREATE INDEX lab_runs_organization_id ON lab_runs USING btree (organization_id);

CREATE INDEX lab_runs_started_at ON lab_runs USING btree (started_at DESC);

ALTER TABLE lab_run_events
    ADD CONSTRAINT lab_run_events_run_id_fkey FOREIGN KEY (run_id) REFERENCES lab_runs(id) ON DELETE CASCADE;

ALTER TABLE lab_run_prompts
    ADD CONSTRAINT lab_run_prompts_run_id_fkey FOREIGN KEY (run_id) REFERENCES lab_runs(id) ON DELETE CASCADE;

ALTER TABLE lab_runs
    ADD CONSTRAINT lab_runs_organization_id_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE;

ALTER TABLE lab_runs
    ADD CONSTRAINT lab_runs_provider_id_fkey FOREIGN KEY (provider_id) REFERENCES providers(id) ON DELETE SET NULL;

