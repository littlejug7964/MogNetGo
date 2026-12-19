-- The title id of each player's last login (which game and region); 0 for
-- logins recorded before it was kept.
ALTER TABLE players ADD COLUMN title_id INTEGER NOT NULL DEFAULT 0;
