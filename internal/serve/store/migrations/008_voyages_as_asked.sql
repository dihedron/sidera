-- A voyage can be changed while its runs wait, or can still be resumed or
-- applied: a run keeps the voyage as it was when it was asked for.
ALTER TABLE runs ADD COLUMN as_asked jsonb NOT NULL DEFAULT '{}';
UPDATE runs r SET as_asked = jsonb_build_object('ID', v.id, 'Name', v.name, 'Project', v.project_id, 'File', v.file, 'Entry', v.entry,
    'Fleet', v.fleet_id, 'Params', v.params, 'Limit', v.hosts)
    FROM voyages v WHERE v.account = r.account AND v.id = r.voyage_id;
