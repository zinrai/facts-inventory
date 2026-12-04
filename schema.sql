-- Applied on every start: it only creates what is missing. One statement
-- at a time, each ending in a semicolon at the end of a line.

-- The newest record of each producer and kind of a host: the inventory.
-- line is the record as the host sent it; data is its data parsed, kept to
-- be queried, and can be rebuilt from line.
CREATE TABLE IF NOT EXISTS latest (
    machine_id   text        NOT NULL,
    producer     text        NOT NULL,
    kind         text        NOT NULL,
    host         text        NOT NULL,
    generated_at timestamptz NOT NULL,
    received_at  timestamptz NOT NULL,
    line         text        NOT NULL,
    data         jsonb       NOT NULL,
    PRIMARY KEY (machine_id, producer, kind)
);

-- Every distinct object in the data of latest that has a value of its own
-- (a package, a disk, a BIOS), once, however many hosts have it: what a
-- search looks through. written keeps the producer's key order for display.
CREATE TABLE IF NOT EXISTS objects (
    id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    producer text  NOT NULL,
    kind     text  NOT NULL,
    obj      jsonb NOT NULL,
    written  text  NOT NULL
);

-- A hash, not obj itself: a B-tree entry cannot hold a large object.
CREATE UNIQUE INDEX IF NOT EXISTS objects_key ON objects (producer, kind, md5(obj::text));

-- Which record holds which object. Deleting a record from latest deletes
-- its rows here, so a host that is gone drops out of every search.
CREATE TABLE IF NOT EXISTS host_objects (
    machine_id text   NOT NULL,
    producer   text   NOT NULL,
    kind       text   NOT NULL,
    object_id  bigint NOT NULL REFERENCES objects,
    PRIMARY KEY (machine_id, producer, kind, object_id),
    FOREIGN KEY (machine_id, producer, kind) REFERENCES latest ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS host_objects_object ON host_objects (object_id);

-- Every string value of an object, a list's items included, to find
-- objects by value through a B-tree rather than by reading each object.
-- COLLATE "C": a prefix is then a range of the index.
CREATE TABLE IF NOT EXISTS object_values (
    value     text COLLATE "C" NOT NULL,
    object_id bigint NOT NULL REFERENCES objects ON DELETE CASCADE,
    PRIMARY KEY (object_id, value)
);

CREATE INDEX IF NOT EXISTS object_values_value ON object_values (value);

-- Values of objects stored before object_values existed.
INSERT INTO object_values (value, object_id)
SELECT v #>> '{}', o.id
FROM objects o, jsonb_path_query(o.obj, '$.* ? (@.type() == "string")') AS v
WHERE NOT EXISTS (SELECT 1 FROM object_values x WHERE x.object_id = o.id)
ON CONFLICT DO NOTHING;

-- What the list of hosts tells of each, kept as its records arrive, not
-- summarized from latest when asked: that reads every record of every
-- host. Derived from latest alone. host is in C, so that a prefix is a
-- range of hosts_host. No foreign key from latest: a host deleted there
-- keeps its row here, and the list leaves out a row without records.
CREATE TABLE IF NOT EXISTS hosts (
    machine_id          text PRIMARY KEY,
    host                text COLLATE "C" NOT NULL,
    last_generated_at   timestamptz NOT NULL,
    last_received_at    timestamptz NOT NULL,
    records             integer     NOT NULL,
    oldest_producer     text        NOT NULL,
    oldest_kind         text        NOT NULL,
    oldest_generated_at timestamptz NOT NULL,
    oldest_received_at  timestamptz NOT NULL
);

-- The orders the hosts are asked in.
CREATE INDEX IF NOT EXISTS hosts_host ON hosts (host, machine_id);
CREATE INDEX IF NOT EXISTS hosts_oldest ON hosts (oldest_generated_at, host, machine_id);
