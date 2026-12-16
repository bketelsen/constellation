-- A reader of all streams of a kind (?stream=KIND/*) reads only the events of
-- that kind after its place in the log, in log order, and not the whole log. The
-- key is the first name of a stream, with its "/": "task/".
CREATE INDEX events_kind ON events (substr(stream, 1, instr(stream, '/')), pos);
