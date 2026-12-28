-- The tables for chats. Scylla finds rows fast only by the partition key, which is
-- the first part of the primary key, so there is one table for each kind of lookup.
-- Migrate splits this file at the semicolons: use none in comments.

-- Whose chat session is this?
CREATE TABLE IF NOT EXISTS chat_sessions (
    session_id text PRIMARY KEY,
    user_id    uuid,
    created_at timestamp
);

-- Which chat sessions does this user have? Newest first.
CREATE TABLE IF NOT EXISTS sessions_by_user (
    user_id    uuid,
    created_at timestamp,
    session_id text,
    title      text,
    PRIMARY KEY ((user_id), created_at, session_id)
) WITH CLUSTERING ORDER BY (created_at DESC, session_id ASC);

-- What was said in this chat session? Newest first, because only the latest
-- messages are needed to go on with a long chat.
CREATE TABLE IF NOT EXISTS messages (
    session_id text,
    seq        int,  -- 1, 2, 3 and so on within the session
    role       text, -- system, user, assistant or tool
    content    text, -- JSON, a string or a list of parts
    model      text, -- which one wrote it, for an answer
    status     text, -- complete or cut_off
    created_at timestamp,
    PRIMARY KEY ((session_id), seq)
) WITH CLUSTERING ORDER BY (seq DESC);
