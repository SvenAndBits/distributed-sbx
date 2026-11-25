-- OpenCode 2.2.6, dc2ffcf8bf26f9e669b6aa22b95f50e12be15e06
-- Verbatim table DDL from packages/core/src/database/migration/
-- 20260611192811_lush_chimera.ts (whitespace normalized).
CREATE TABLE `credential` (
  `id` text PRIMARY KEY,
  `integration_id` text,
  `label` text NOT NULL,
  `value` text NOT NULL,
  `connector_id` text,
  `method_id` text,
  `active` integer,
  `time_created` integer NOT NULL,
  `time_updated` integer NOT NULL
);
