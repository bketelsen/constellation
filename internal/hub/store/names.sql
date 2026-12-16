-- A reader of whole stream names (?stream=thread/1) reads only the events of
-- those streams after its place in the log, and not each stream from its start.
CREATE INDEX events_stream_pos ON events (stream, pos);
