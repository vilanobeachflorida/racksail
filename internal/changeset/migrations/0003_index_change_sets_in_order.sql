-- Lists show the newest change sets first. With this a page is read in that
-- order; without it every change set kept was read and sorted for each page.
CREATE INDEX change_sets_by_id ON change_sets (dry_run, id);
