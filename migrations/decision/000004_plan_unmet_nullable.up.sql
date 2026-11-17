-- Make decision_plans.unmet_value nullable. The scalar residual is a
-- planner-defined summary: kinds without a quantitative residual (e.g.
-- switch objectives) leave it NULL. Feasibility stays mandatory.
-- Keep migrations/initdb/92-decision-plan.sql in sync with this file.

ALTER TABLE decision_plans
    ALTER COLUMN unmet_value DROP NOT NULL;
