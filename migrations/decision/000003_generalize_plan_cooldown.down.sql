-- Revert 000003: restore power/SOC-specific column names.

ALTER TABLE decision_plans
    RENAME COLUMN unmet_value TO unmet_power_kw;

ALTER TABLE decision_policy_cooldowns
    DROP CONSTRAINT IF EXISTS chk_decision_policy_cooldowns_trigger;

ALTER TABLE decision_policy_cooldowns
    RENAME COLUMN trigger TO direction;

ALTER TABLE decision_policy_cooldowns
    ADD CONSTRAINT chk_decision_policy_cooldowns_direction
        CHECK (direction IN ('charge', 'discharge'));
