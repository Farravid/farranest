-- A person named the machine: the hostname its agent reports no longer renames it.
ALTER TABLE machines ADD COLUMN name_set INTEGER NOT NULL DEFAULT 0;
-- Before this column: any edit by someone other than Farranest may have been the name.
UPDATE machines SET name_set = 1 WHERE 'machine:' || id IN (SELECT target FROM audit WHERE action = 'machine.update' AND actor_kind <> 'system');
