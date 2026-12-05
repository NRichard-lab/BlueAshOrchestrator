-- Widen the sessions.harness CHECK to allow the Local harness, which runs a
-- linked coding CLI against a model endpoint on this machine. The harness
-- shipped without this migration, so every session started on it was refused
-- by the CHECK.
-- SQLite cannot ALTER a CHECK constraint, so rewrite the sessions schema.
--
-- Every historical harness variant ends with the retained 'fake' fixture
-- harness, so anchoring on that tail widens whichever shape a database arrives
-- with instead of enumerating each one. writable_schema changes run outside a
-- transaction; RESET forces SQLite to reparse the schema.
--
-- usage_bindings carries its own narrower harness CHECK (harnesses whose usage AO
-- can bind to a provider account). Prior harness migrations left it alone and
-- this one does too.

-- +goose NO TRANSACTION
-- +goose Up
-- +goose StatementBegin
PRAGMA writable_schema = ON;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE sqlite_master
SET sql = replace(sql, '''fake''))', '''local'', ''fake''))')
WHERE type = 'table' AND name = 'sessions'
  AND sql LIKE '%CHECK (harness IN (%'
  AND sql LIKE '%''minimax-code''%'
  AND sql NOT LIKE '%''local''%';
-- +goose StatementEnd
-- +goose StatementBegin
PRAGMA writable_schema = RESET;
-- +goose StatementEnd

-- +goose Down
-- Harness repair may insert later harnesses after Local instead of before
-- 'fake', so remove the entry wherever it sits in the list.
-- +goose StatementBegin
PRAGMA writable_schema = ON;
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE sqlite_master
SET sql = replace(sql, ', ''local''', '')
WHERE type = 'table' AND name = 'sessions';
-- +goose StatementEnd
-- +goose StatementBegin
PRAGMA writable_schema = RESET;
-- +goose StatementEnd
