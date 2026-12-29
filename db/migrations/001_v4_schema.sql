-- My Incurred Cost (MIC) — v4 Payment-Free Master Schema (PostgreSQL 15+)
-- Strict mapping: ObjectId -> uuid, Decimal128 -> numeric(20,8), Date -> timestamptz (UTC), Embedded -> jsonb

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- 1. Accounts / Users (no account_type tiers or subscription_status in v4)
CREATE TABLE IF NOT EXISTS users (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email               text NOT NULL UNIQUE,
    password_hash       text NOT NULL,
    name                text NOT NULL DEFAULT '',
    raw_retention_days  integer NOT NULL DEFAULT 90 CHECK (raw_retention_days >= 1),
    suspended_at        timestamptz,
    plan                text NOT NULL DEFAULT 'free' CHECK (plan IN ('free', 'pro', 'agency')),
    plan_updated_at     timestamptz,
    billing_customer_id text NOT NULL DEFAULT '',
    display_currency    text NOT NULL DEFAULT 'USD',
    custom_fx_rate      numeric(20,8),
    created_at          timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE users ADD COLUMN IF NOT EXISTS suspended_at timestamptz;
ALTER TABLE users ADD COLUMN IF NOT EXISTS plan text NOT NULL DEFAULT 'free';
ALTER TABLE users ADD COLUMN IF NOT EXISTS plan_updated_at timestamptz;
ALTER TABLE users ADD COLUMN IF NOT EXISTS billing_customer_id text NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN IF NOT EXISTS display_currency text NOT NULL DEFAULT 'USD';
ALTER TABLE users ADD COLUMN IF NOT EXISTS custom_fx_rate numeric(20,8);

-- Dashboard login sessions (stores SHA-256 hash of bearer/cookie token only)
CREATE TABLE IF NOT EXISTS sessions (
    token_hash text PRIMARY KEY,
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);

-- Pending signup OTP verifications (3-minute TTL + per-email request & guess caps; stores SHA-256 code_hash only)
CREATE TABLE IF NOT EXISTS signup_verifications (
    email           text PRIMARY KEY,
    name            text NOT NULL DEFAULT '',
    password_hash   text NOT NULL,
    code_hash       text NOT NULL,
    expires_at      timestamptz NOT NULL,
    request_count   integer NOT NULL DEFAULT 1,
    window_start    timestamptz NOT NULL DEFAULT now(),
    verify_attempts integer NOT NULL DEFAULT 0,
    last_sent_at    timestamptz NOT NULL DEFAULT now()
);

-- Pending password reset OTP verifications (Wave 2 UI-4: 3-minute TTL, hashed code only)
CREATE TABLE IF NOT EXISTS password_resets (
    email           text PRIMARY KEY REFERENCES users(email) ON DELETE CASCADE,
    code_hash       text NOT NULL,
    expires_at      timestamptz NOT NULL,
    request_count   integer NOT NULL DEFAULT 1,
    window_start    timestamptz NOT NULL DEFAULT now(),
    verify_attempts integer NOT NULL DEFAULT 0,
    last_sent_at    timestamptz NOT NULL DEFAULT now()
);

-- 2. Sites (each site maps to a cloud tag key + value; pulse_token is a public non-secret visitor beacon ID)
CREATE TABLE IF NOT EXISTS sites (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name            text NOT NULL,
    cloud_tag_key   text NOT NULL,
    cloud_tag_value text NOT NULL,
    pulse_token     text NOT NULL DEFAULT ('mic_pub_' || encode(gen_random_bytes(8), 'hex')),
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (user_id, cloud_tag_key, cloud_tag_value)
);
ALTER TABLE sites ADD COLUMN IF NOT EXISTS pulse_token text;
UPDATE sites SET pulse_token = 'mic_pub_' || encode(gen_random_bytes(8), 'hex') WHERE pulse_token IS NULL;
ALTER TABLE sites ALTER COLUMN pulse_token SET DEFAULT ('mic_pub_' || encode(gen_random_bytes(8), 'hex'));
ALTER TABLE sites ALTER COLUMN pulse_token SET NOT NULL;
CREATE INDEX IF NOT EXISTS idx_sites_user_id ON sites(user_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_sites_pulse_token ON sites(pulse_token);

-- 15. Privacy-First Live Active Visitors (Ps6 #2: daily-salted SHA-256 hash only, zero cookies, zero raw IPs)
CREATE TABLE IF NOT EXISTS site_visitors (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id      uuid NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    visitor_hash text NOT NULL,
    day_utc      date NOT NULL,
    last_path    text NOT NULL DEFAULT '/',
    first_seen   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    hits         integer NOT NULL DEFAULT 1,
    UNIQUE (site_id, visitor_hash, day_utc)
);
CREATE INDEX IF NOT EXISTS idx_site_visitors_active ON site_visitors(site_id, last_seen_at DESC);
CREATE INDEX IF NOT EXISTS idx_site_visitors_day ON site_visitors(site_id, day_utc DESC);

-- 3. Customers (optional, Phase 3 internal tracking)
CREATE TABLE IF NOT EXISTS customers (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id    uuid REFERENCES sites(id) ON DELETE SET NULL,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_customers_user_id ON customers(user_id);

-- 4. Per-Site API Keys (Phase 2 ingestion; stores hash + prefix only, never raw key)
CREATE TABLE IF NOT EXISTS api_keys (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id    uuid NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    key_hash   text NOT NULL UNIQUE,
    prefix     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);
CREATE INDEX IF NOT EXISTS idx_api_keys_site_id ON api_keys(site_id);

-- 5. Cloud Integrations (Rule 7: config holds non-secret settings; secret_ref points to secrets manager/env)
CREATE TABLE IF NOT EXISTS integrations (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider            text NOT NULL CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel')),
    auth_type           text NOT NULL CHECK (auth_type IN ('iam_role', 'export', 'token', 'oauth')),
    config              jsonb NOT NULL DEFAULT '{}'::jsonb,
    secret_ref          text,
    sync_interval_hours integer NOT NULL DEFAULT 12 CHECK (sync_interval_hours >= 1),
    status              text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'error', 'revoked')),
    last_synced_at      timestamptz,
    last_error          text,
    cost_as_of          timestamptz,
    created_at          timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_integrations_user_id ON integrations(user_id);

-- 6. Cloud Costs (imported provider billing lines; site_id = NULL means unallocated)
CREATE TABLE IF NOT EXISTS cloud_costs (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id        uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    integration_id uuid NOT NULL REFERENCES integrations(id) ON DELETE CASCADE,
    provider       text NOT NULL CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel')),
    site_id        uuid REFERENCES sites(id) ON DELETE SET NULL,
    service        text NOT NULL,
    cost           numeric(20,8) NOT NULL,
    currency       text NOT NULL DEFAULT 'USD',
    cost_usd       numeric(20,8) NOT NULL,
    fx_rate        numeric(20,8) NOT NULL DEFAULT 1,
    usage_start    timestamptz NOT NULL,
    usage_end      timestamptz NOT NULL,
    tags           jsonb NOT NULL DEFAULT '{}'::jsonb,
    line_key       text NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (integration_id, line_key)
);
CREATE INDEX IF NOT EXISTS idx_cloud_costs_user_period ON cloud_costs(user_id, usage_start, usage_end);
CREATE INDEX IF NOT EXISTS idx_cloud_costs_site_id ON cloud_costs(site_id);

-- 7. Raw Usage Events (Phase 2 native metering)
CREATE TABLE IF NOT EXISTS usage_events (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id           uuid NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    customer_id       uuid REFERENCES customers(id) ON DELETE SET NULL,
    event_id          text NOT NULL,
    event_type        text NOT NULL CHECK (event_type IN ('bandwidth', 'storage_snapshot', 'api_call', 'page_view', 'compute')),
    amount            numeric(20,8) NOT NULL,
    unit              text NOT NULL,
    timestamp         timestamptz NOT NULL,
    received_at       timestamptz NOT NULL DEFAULT now(),
    rolled_up_at      timestamptz,
    billing_timestamp timestamptz NOT NULL,
    UNIQUE (site_id, event_id)
);
CREATE INDEX IF NOT EXISTS idx_usage_events_unrolled ON usage_events(site_id, billing_timestamp) WHERE rolled_up_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_usage_events_bucket ON usage_events(site_id, event_type, billing_timestamp);
CREATE INDEX IF NOT EXISTS idx_usage_events_rolled_up_at ON usage_events(rolled_up_at) WHERE rolled_up_at IS NOT NULL;

-- Phase 2: last hourly rollup run (drives usage_as_of)
CREATE TABLE IF NOT EXISTS rollup_state (
    id          boolean PRIMARY KEY DEFAULT true CHECK (id),
    last_run_at timestamptz
);

-- 8. Usage Rollups (Phase 2; requires PostgreSQL 15+ for UNIQUE NULLS NOT DISTINCT)
CREATE TABLE IF NOT EXISTS usage_rollups (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id      uuid NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    customer_id  uuid REFERENCES customers(id) ON DELETE SET NULL,
    event_type   text NOT NULL,
    unit         text NOT NULL,
    granularity  text NOT NULL CHECK (granularity IN ('hour', 'day', 'month')),
    bucket_start timestamptz NOT NULL,
    amount       numeric(20,8) NOT NULL,
    event_count  integer NOT NULL DEFAULT 0,
    UNIQUE NULLS NOT DISTINCT (site_id, customer_id, event_type, granularity, bucket_start)
);
CREATE INDEX IF NOT EXISTS idx_usage_rollups_lookup ON usage_rollups(site_id, granularity, bucket_start DESC);

-- 9. Immutable Billing Rates (Phase 3; append-only with effective_date)
CREATE TABLE IF NOT EXISTS billing_rates (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id        uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id        uuid REFERENCES sites(id) ON DELETE CASCADE,
    event_type     text NOT NULL,
    rate_per_unit  numeric(20,8) NOT NULL,
    unit           text NOT NULL,
    currency       text NOT NULL DEFAULT 'USD',
    effective_date timestamptz NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_billing_rates_lookup ON billing_rates(user_id, event_type, effective_date DESC);

-- 10. Period Totals (v4: status is open or final only; all totals in USD)
CREATE TABLE IF NOT EXISTS billing_totals (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    site_id       uuid NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    customer_id   uuid REFERENCES customers(id) ON DELETE SET NULL,
    period_start  timestamptz NOT NULL,
    period_end    timestamptz NOT NULL,
    usage_charges numeric(20,8) NOT NULL DEFAULT 0,
    cloud_cost    numeric(20,8) NOT NULL DEFAULT 0,
    margin        numeric(20,8) NOT NULL DEFAULT 0,
    breakdown     jsonb NOT NULL DEFAULT '{}'::jsonb,
    usage_as_of   timestamptz,
    cost_as_of    timestamptz,
    status        text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'final')),
    currency      text NOT NULL DEFAULT 'USD',
    UNIQUE NULLS NOT DISTINCT (site_id, customer_id, period_start)
);
CREATE INDEX IF NOT EXISTS idx_billing_totals_site_period_status ON billing_totals(site_id, period_start, status);

-- 11. Refresh Snapshots (Phase 5 sync-to-sync change deltas; site_id = NULL for unallocated)
CREATE TABLE IF NOT EXISTS refresh_snapshots (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id       uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id       uuid REFERENCES sites(id) ON DELETE CASCADE,
    taken_at      timestamptz NOT NULL,
    period_start  timestamptz NOT NULL,
    running_cost  numeric(20,8) NOT NULL DEFAULT 0,
    usage_charges numeric(20,8) NOT NULL DEFAULT 0,
    margin        numeric(20,8) NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_refresh_snapshots_lookup ON refresh_snapshots(user_id, site_id, taken_at DESC);

-- 12. Cross-Check Rules (Phase 4: Provider Billed vs. App Metered Variance Thresholds)
CREATE TABLE IF NOT EXISTS crosscheck_rules (
    id                    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id               uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id               uuid REFERENCES sites(id) ON DELETE CASCADE,
    name                  text NOT NULL,
    provider              text NOT NULL DEFAULT 'aws' CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', '*')),
    service_filter        text NOT NULL DEFAULT '*',
    event_type            text NOT NULL CHECK (event_type IN ('bandwidth', 'storage_snapshot', 'api_call', 'page_view', 'compute')),
    expected_usd_per_unit numeric(20,8) NOT NULL CHECK (expected_usd_per_unit >= 0),
    tolerance_pct         numeric(10,4) NOT NULL DEFAULT 10.0000 CHECK (tolerance_pct >= 0),
    min_drift_usd         numeric(20,8) NOT NULL DEFAULT 0.50000000 CHECK (min_drift_usd >= 0),
    created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_crosscheck_rules_user ON crosscheck_rules(user_id);

-- 13. Budget-Alert Webhook Endpoints (Phase 5; stores SHA-256 token_hash + secret_ref only, never raw secret)
CREATE TABLE IF NOT EXISTS webhook_endpoints (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider    text NOT NULL CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', '*')),
    label       text NOT NULL,
    prefix      text NOT NULL,
    token_hash  text NOT NULL UNIQUE,
    secret_ref  text NOT NULL DEFAULT 'env:MIC_WEBHOOK_SECRET',
    created_at  timestamptz NOT NULL DEFAULT now(),
    revoked_at  timestamptz
);
CREATE INDEX IF NOT EXISTS idx_webhook_endpoints_user ON webhook_endpoints(user_id);

-- 14. Budget Alerts (Phase 5 inbound signed provider budget notifications)
CREATE TABLE IF NOT EXISTS budget_alerts (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id         uuid REFERENCES sites(id) ON DELETE SET NULL,
    endpoint_id     uuid REFERENCES webhook_endpoints(id) ON DELETE SET NULL,
    provider        text NOT NULL CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel')),
    budget_name     text NOT NULL,
    severity        text NOT NULL DEFAULT 'warning' CHECK (severity IN ('info', 'warning', 'critical')),
    threshold_usd   numeric(20,8) NOT NULL DEFAULT 0,
    actual_usd      numeric(20,8) NOT NULL DEFAULT 0,
    currency        text NOT NULL DEFAULT 'USD',
    message         text NOT NULL DEFAULT '',
    signature_valid boolean NOT NULL DEFAULT false,
    raw_payload     jsonb NOT NULL DEFAULT '{}'::jsonb,
    received_at     timestamptz NOT NULL DEFAULT now(),
    acknowledged_at timestamptz
);
CREATE INDEX IF NOT EXISTS idx_budget_alerts_user_time ON budget_alerts(user_id, received_at DESC);

-- Idempotent constraint upgrade (TB-5 + Ps6 #10: skips locks once 'cpanel' + AI providers + AI event types are present)
DO $$
DECLARE
    r record;
    prov_ok int;
    ev_ok int;
    auth_ok int;
BEGIN
    SELECT COUNT(DISTINCT conrelid)
    INTO prov_ok
    FROM pg_constraint
    WHERE contype = 'c'
      AND conrelid IN (
          'integrations'::regclass,
          'cloud_costs'::regclass,
          'crosscheck_rules'::regclass,
          'webhook_endpoints'::regclass,
          'budget_alerts'::regclass
      )
      AND pg_get_constraintdef(oid) LIKE '%provider%'
      AND pg_get_constraintdef(oid) LIKE '%custom%';

    IF prov_ok < 5 THEN
        FOR r IN
            SELECT conrelid::regclass::text AS tbl, conname
            FROM pg_constraint
            WHERE contype = 'c'
              AND conrelid IN (
                  'integrations'::regclass,
                  'cloud_costs'::regclass,
                  'crosscheck_rules'::regclass,
                  'webhook_endpoints'::regclass,
                  'budget_alerts'::regclass
              )
              AND pg_get_constraintdef(oid) LIKE '%provider%'
        LOOP
            EXECUTE format('ALTER TABLE %s DROP CONSTRAINT IF EXISTS %I', r.tbl, r.conname);
        END LOOP;

        ALTER TABLE integrations ADD CONSTRAINT integrations_provider_check
            CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', 'custom', 'openai', 'gemini', 'anthropic'));
        ALTER TABLE cloud_costs ADD CONSTRAINT cloud_costs_provider_check
            CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', 'custom', 'openai', 'gemini', 'anthropic'));
        ALTER TABLE crosscheck_rules ADD CONSTRAINT crosscheck_rules_provider_check
            CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', 'custom', 'openai', 'gemini', 'anthropic', '*'));
        ALTER TABLE webhook_endpoints ADD CONSTRAINT webhook_endpoints_provider_check
            CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', 'custom', 'openai', 'gemini', 'anthropic', '*'));
        ALTER TABLE budget_alerts ADD CONSTRAINT budget_alerts_provider_check
            CHECK (provider IN ('aws', 'cpanel', 'gcp', 'azure', 'cloudflare', 'vercel', 'custom', 'openai', 'gemini', 'anthropic'));
    END IF;

    SELECT COUNT(*)
    INTO auth_ok
    FROM pg_constraint
    WHERE contype = 'c'
      AND conrelid = 'integrations'::regclass
      AND pg_get_constraintdef(oid) LIKE '%auth_type%'
      AND pg_get_constraintdef(oid) LIKE '%manual%';

    IF auth_ok < 1 THEN
        FOR r IN
            SELECT conname
            FROM pg_constraint
            WHERE contype = 'c'
              AND conrelid = 'integrations'::regclass
              AND pg_get_constraintdef(oid) LIKE '%auth_type%'
        LOOP
            EXECUTE format('ALTER TABLE integrations DROP CONSTRAINT IF EXISTS %I', r.conname);
        END LOOP;

        ALTER TABLE integrations ADD CONSTRAINT integrations_auth_type_check
            CHECK (auth_type IN ('iam_role', 'export', 'token', 'oauth', 'manual'));
    END IF;

    SELECT COUNT(*)
    INTO ev_ok
    FROM pg_constraint
    WHERE contype = 'c'
      AND conrelid IN ('usage_events'::regclass, 'crosscheck_rules'::regclass)
      AND pg_get_constraintdef(oid) LIKE '%event_type%'
      AND pg_get_constraintdef(oid) LIKE '%llm_tokens%';

    IF ev_ok < 2 THEN
        FOR r IN
            SELECT conrelid::regclass::text AS tbl, conname
            FROM pg_constraint
            WHERE contype = 'c'
              AND conrelid IN ('usage_events'::regclass, 'crosscheck_rules'::regclass)
              AND pg_get_constraintdef(oid) LIKE '%event_type%'
        LOOP
            EXECUTE format('ALTER TABLE %s DROP CONSTRAINT IF EXISTS %I', r.tbl, r.conname);
        END LOOP;

        ALTER TABLE usage_events ADD CONSTRAINT usage_events_event_type_check
            CHECK (event_type IN ('bandwidth', 'storage_snapshot', 'api_call', 'page_view', 'compute', 'llm_tokens', 'agent_run'));
        ALTER TABLE crosscheck_rules ADD CONSTRAINT crosscheck_rules_event_type_check
            CHECK (event_type IN ('bandwidth', 'storage_snapshot', 'api_call', 'page_view', 'compute', 'llm_tokens', 'agent_run'));
    END IF;
END $$;

-- 16. Plan Change & Payment Webhook Audit Log (AI-9: Freemium Plan Engine)
CREATE TABLE IF NOT EXISTS plan_events (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id        uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider       text NOT NULL DEFAULT 'manual' CHECK (provider IN ('manual', 'paystack', 'lemonsqueezy', 'paddle', 'system')),
    event_type     text NOT NULL,
    from_plan      text NOT NULL DEFAULT 'free',
    to_plan        text NOT NULL,
    amount_display text NOT NULL DEFAULT '',
    external_ref   text NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_plan_events_user ON plan_events(user_id, created_at DESC);

-- 17. Read-Only Client Share Links (AI-6: Branded / White-Label Client Reports)
CREATE TABLE IF NOT EXISTS client_share_links (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id     uuid NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
    customer_id uuid REFERENCES customers(id) ON DELETE SET NULL,
    label       text NOT NULL,
    share_slug  text NOT NULL UNIQUE,
    white_label boolean NOT NULL DEFAULT false,
    expires_at  timestamptz,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_client_share_links_user ON client_share_links(user_id, created_at DESC);

-- 18. Proactive Spend-Spike & Digest Alert Channels (AI-8: Brevo Email + Slack/Discord/Telegram)
CREATE TABLE IF NOT EXISTS alert_channels (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    channel_type     text NOT NULL CHECK (channel_type IN ('email', 'slack', 'discord', 'telegram', 'webhook')),
    label            text NOT NULL,
    target           text NOT NULL,
    spike_multiplier numeric(10,2) NOT NULL DEFAULT 2.00 CHECK (spike_multiplier >= 1.10),
    monthly_cap_usd  numeric(20,8) NOT NULL DEFAULT 0 CHECK (monthly_cap_usd >= 0),
    weekly_digest    boolean NOT NULL DEFAULT true,
    enabled          boolean NOT NULL DEFAULT true,
    last_notified_at timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_alert_channels_user ON alert_channels(user_id);

-- 19. Automated AI/Agent Outbound HMAC Circuit-Breakers (Ps6 #10 Capstone)
CREATE TABLE IF NOT EXISTS circuit_breakers (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id           uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id           uuid REFERENCES sites(id) ON DELETE CASCADE,
    customer_id       uuid REFERENCES customers(id) ON DELETE SET NULL,
    name              text NOT NULL,
    max_monthly_usd   numeric(20,8) NOT NULL DEFAULT 0 CHECK (max_monthly_usd >= 0),
    min_margin_usd    numeric(20,8),
    webhook_url       text NOT NULL,
    enabled           boolean NOT NULL DEFAULT true,
    last_triggered_at timestamptz,
    trigger_count     integer NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_circuit_breakers_user ON circuit_breakers(user_id);

CREATE TABLE IF NOT EXISTS circuit_breaker_events (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    breaker_id   uuid NOT NULL REFERENCES circuit_breakers(id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    reason       text NOT NULL,
    actual_usd   numeric(20,8) NOT NULL DEFAULT 0,
    margin_usd   numeric(20,8) NOT NULL DEFAULT 0,
    http_status  integer NOT NULL DEFAULT 0,
    delivered    boolean NOT NULL DEFAULT false,
    triggered_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_cb_events_user ON circuit_breaker_events(user_id, triggered_at DESC);

-- 20. Website Uptime, Outage Recovery & SSL Expiry Monitor (Ps6 #8 / Ps-8: Neon-friendly incident-only DB writes)
CREATE TABLE IF NOT EXISTS uptime_monitors (
    id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id           uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    site_id           uuid REFERENCES sites(id) ON DELETE SET NULL,
    name              text NOT NULL,
    target_url        text NOT NULL,
    interval_minutes  integer NOT NULL DEFAULT 15 CHECK (interval_minutes >= 3 AND interval_minutes <= 1440),
    enabled           boolean NOT NULL DEFAULT true,
    current_status    text NOT NULL DEFAULT 'unknown' CHECK (current_status IN ('unknown', 'up', 'down')),
    last_status_code  integer NOT NULL DEFAULT 0,
    last_latency_ms   integer NOT NULL DEFAULT 0,
    last_error        text NOT NULL DEFAULT '',
    ssl_expires_at    timestamptz,
    last_checked_at   timestamptz,
    last_changed_at   timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_uptime_monitors_user ON uptime_monitors(user_id, created_at DESC);

CREATE TABLE IF NOT EXISTS uptime_incidents (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    monitor_id       uuid NOT NULL REFERENCES uptime_monitors(id) ON DELETE CASCADE,
    user_id          uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    started_at       timestamptz NOT NULL DEFAULT now(),
    resolved_at      timestamptz,
    cause            text NOT NULL,
    status_code      integer NOT NULL DEFAULT 0,
    duration_seconds integer NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_uptime_incidents_user ON uptime_incidents(user_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_uptime_incidents_open ON uptime_incidents(monitor_id) WHERE resolved_at IS NULL;

-- 21. Private 1-on-1 Zero-Downtime Migration & Server Help Chat (Ps6 #9 / Ps-9)
CREATE TABLE IF NOT EXISTS migration_threads (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    subject             text NOT NULL,
    site_name           text NOT NULL DEFAULT '',
    current_platform    text NOT NULL DEFAULT '',
    target_platform     text NOT NULL DEFAULT '',
    current_spend       text NOT NULL DEFAULT '',
    estimated_savings   text NOT NULL DEFAULT '',
    source_type         text NOT NULL DEFAULT 'aws_cloud',
    dns_provider        text NOT NULL DEFAULT 'cloudflare',
    preserve_mx         boolean NOT NULL DEFAULT true,
    repo_or_backup_url  text NOT NULL DEFAULT '',
    handoff_checklist   text NOT NULL DEFAULT '',
    vault_ciphertext    text NOT NULL DEFAULT '',
    vault_updated_at    timestamptz,
    authorized_by_owner boolean NOT NULL DEFAULT false,
    status              text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'quoted', 'in_progress', 'completed', 'closed')),
    quote_display       text NOT NULL DEFAULT '',
    payment_url         text NOT NULL DEFAULT '',
    unread_by_admin     boolean NOT NULL DEFAULT true,
    unread_by_user      boolean NOT NULL DEFAULT false,
    last_message_at     timestamptz NOT NULL DEFAULT now(),
    created_at          timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS source_type text NOT NULL DEFAULT 'aws_cloud';
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS dns_provider text NOT NULL DEFAULT 'cloudflare';
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS preserve_mx boolean NOT NULL DEFAULT true;
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS repo_or_backup_url text NOT NULL DEFAULT '';
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS handoff_checklist text NOT NULL DEFAULT '';
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS vault_ciphertext text NOT NULL DEFAULT '';
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS vault_updated_at timestamptz;
ALTER TABLE migration_threads ADD COLUMN IF NOT EXISTS authorized_by_owner boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_migration_threads_user ON migration_threads(user_id, last_message_at DESC);
CREATE INDEX IF NOT EXISTS idx_migration_threads_admin ON migration_threads(unread_by_admin DESC, last_message_at DESC);

CREATE TABLE IF NOT EXISTS migration_messages (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    thread_id   uuid NOT NULL REFERENCES migration_threads(id) ON DELETE CASCADE,
    sender_role text NOT NULL CHECK (sender_role IN ('user', 'admin')),
    sender_name text NOT NULL DEFAULT '',
    body        text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_migration_messages_thread ON migration_messages(thread_id, created_at ASC);
