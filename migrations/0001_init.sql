-- Players seen at login, keyed by GameSpy profile id.
CREATE TABLE players (
    profile_id INTEGER PRIMARY KEY,
    first_seen TEXT    NOT NULL,
    last_seen  TEXT    NOT NULL,
    last_addr  TEXT    NOT NULL,
    logins     INTEGER NOT NULL DEFAULT 0
);

-- Letters between players. payload is the letter exactly as the DS sent it;
-- the other columns are decoded copies for moderation and stats. There is no
-- foreign key on the ids: a recipient may not have logged in yet.
CREATE TABLE letters (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    sender_id    INTEGER NOT NULL,
    recipient_id INTEGER NOT NULL,
    kind         INTEGER NOT NULL,
    sender_name  TEXT    NOT NULL,
    body_text    TEXT    NOT NULL,
    payload      BLOB    NOT NULL,
    uploaded_at  TEXT    NOT NULL,
    delivered_at TEXT,
    hidden       INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX letters_inbox ON letters (recipient_id, id)
    WHERE delivered_at IS NULL AND hidden = 0;

CREATE INDEX letters_delivered ON letters (delivered_at)
    WHERE delivered_at IS NOT NULL;
