-- other_n mixes maintenance with checks that could not tell and machines that
-- were switched off. maint_n is the part of other_n that was maintenance. In the
-- rows from before nobody knows how much was, so they say none.
ALTER TABLE rollups ADD COLUMN maint_n INTEGER NOT NULL DEFAULT 0;
