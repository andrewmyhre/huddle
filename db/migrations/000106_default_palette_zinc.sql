-- +goose Up

-- IMM-3064: Zinc is the default palette for everyone. The column default moves
-- from 'soft' to 'zinc' (new rows, and the COALESCE in PatchUserSettings, which
-- changes with it), and every row that holds 'soft' moves to 'zinc'.
--
-- A stored 'soft' cannot be told apart from never having chosen: 000055 made it
-- the default, and a person who picked Soft on purpose wrote the same value as
-- one who never opened the picker. So everyone on 'soft' moves, and a person
-- who wants Soft chooses it again. Rows holding any other palette are left
-- alone. Running it twice changes nothing the second time.
ALTER TABLE user_settings ALTER COLUMN palette SET DEFAULT 'zinc';

UPDATE user_settings SET palette = 'zinc' WHERE palette = 'soft';

-- +goose Down

-- Only the default goes back. The rows moved above cannot be moved back: after
-- the Up a 'zinc' row might be one that was moved or one chosen, and the two
-- cannot be told apart, so they stay on Zinc.
ALTER TABLE user_settings ALTER COLUMN palette SET DEFAULT 'soft';
