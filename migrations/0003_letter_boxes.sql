-- Letters are kept per game and mailbox (the first word of the mail
-- requests; FF3 only uses box 1). Letters stored before this are FF3's.
-- sender_name, body_text and kind are only decoded for FF3 letters.
ALTER TABLE letters ADD COLUMN game TEXT NOT NULL DEFAULT 'ff3';
ALTER TABLE letters ADD COLUMN box INTEGER NOT NULL DEFAULT 1;

DROP INDEX letters_inbox;
CREATE INDEX letters_inbox ON letters (game, recipient_id, box, id)
    WHERE delivered_at IS NULL AND hidden = 0;
