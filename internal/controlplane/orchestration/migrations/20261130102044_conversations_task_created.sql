-- +goose Up
-- A Task's latest Conversation, so that LatestConversationOfTask and ListChatWorktrees read it by its Task instead of
-- all of conversations, once per ready Task on every pass of the scheduler (issue #1586). The unique index on task_id
-- covers only open Conversations. The rowid that breaks a tie of created_at is in every index entry.
CREATE INDEX conversations_task_created ON conversations (task_id, created_at);

-- +goose Down
DROP INDEX conversations_task_created;
