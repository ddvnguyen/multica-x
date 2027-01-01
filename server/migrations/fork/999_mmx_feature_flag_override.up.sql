-- M-1312: Owner-toggleable DB overrides for mmx_* feature flags.
-- Fork-owned table; env kill-switch (FF_MMX_*=false) still takes precedence.
CREATE TABLE IF NOT EXISTS mmx_feature_flag_override (
    flag_key TEXT PRIMARY KEY,
    enabled BOOLEAN NOT NULL,
    updated_by UUID,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
