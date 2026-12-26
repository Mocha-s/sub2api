ALTER TABLE channel_model_pricing
    ADD COLUMN IF NOT EXISTS audio_model_prices JSONB NOT NULL DEFAULT '{}'::jsonb;
