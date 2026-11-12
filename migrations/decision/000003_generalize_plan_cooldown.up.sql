-- Generalize plan and cooldown columns so they no longer name power/SOC semantics.
-- decision_plans.unmet_power_kw -> unmet_value: the unit is defined by the planner
-- (kW for power planners). decision_policy_cooldowns.direction -> slot: an opaque
-- sub-key whose meaning the policy kind defines (SOC uses charge/discharge;
-- kinds without sub-slots use 'default').
-- Keep migrations/initdb/92-decision-plan.sql in sync with this file.

ALTER TABLE decision_plans
    RENAME COLUMN unmet_power_kw TO unmet_value;

ALTER TABLE decision_policy_cooldowns
    DROP CONSTRAINT IF EXISTS chk_decision_policy_cooldowns_direction;

ALTER TABLE decision_policy_cooldowns
    RENAME COLUMN direction TO slot;

ALTER TABLE decision_policy_cooldowns
    ADD CONSTRAINT chk_decision_policy_cooldowns_slot
        CHECK (btrim(slot) <> '');
