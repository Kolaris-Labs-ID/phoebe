-- Meeting tombstones outlive the account purge (api.md: a deleted meeting id can never be
-- recreated, also after purge). The purge clears the owner instead of removing the row, so
-- what remains is only the meeting id and deleted_at. The index keeps that SET NULL from
-- scanning the ever-growing table.
ALTER TABLE deleted_meetings
    ALTER COLUMN user_id DROP NOT NULL,
    DROP CONSTRAINT deleted_meetings_user_id_fkey,
    ADD FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE SET NULL;
CREATE INDEX deleted_meetings_user_idx ON deleted_meetings (user_id) WHERE user_id IS NOT NULL;
