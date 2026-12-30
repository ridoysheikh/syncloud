-- +goose Up
-- Chosen public ports and the port table.

-- The same public port may be held on different load balancers, so UNIQUE goes;
-- the port table below refuses a second holder on one node.
CREATE TABLE service_routing_new (
    service_id     TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    port_name      TEXT NOT NULL,
    generated      INTEGER NOT NULL DEFAULT 1,
    label          TEXT UNIQUE,
    public_port    INTEGER,
    allow          TEXT NOT NULL DEFAULT '[]',
    port_mode      TEXT NOT NULL DEFAULT 'auto', -- auto | chosen
    proxy_protocol INTEGER NOT NULL DEFAULT 0,   -- tcp: send PROXY v2 to the app
    tls            TEXT NOT NULL DEFAULT '',     -- tcp: '' (raw) | terminate
    PRIMARY KEY (service_id, port_name)
);
INSERT INTO service_routing_new (service_id, port_name, generated, label, public_port, allow)
    SELECT service_id, port_name, generated, label, public_port, allow FROM service_routing;
DROP TABLE service_routing;
ALTER TABLE service_routing_new RENAME TO service_routing;

-- Every public port per load-balancer node; the key makes duplicates impossible.
-- The controller fills it at start.
CREATE TABLE public_ports (
    node       TEXT NOT NULL,    -- node name
    protocol   TEXT NOT NULL,    -- tcp | udp
    port       INTEGER NOT NULL,
    owner_kind TEXT NOT NULL,    -- service | database
    owner_id   TEXT NOT NULL,
    port_name  TEXT NOT NULL,    -- the service's port, or rw/ro for databases
    mode       TEXT NOT NULL DEFAULT 'auto',
    created_at INTEGER NOT NULL, -- unix nanoseconds: the first holder of a number keeps its Traefik names
    PRIMARY KEY (node, protocol, port)
);
CREATE INDEX public_ports_owner ON public_ports (owner_kind, owner_id);

-- +goose Down
DROP TABLE public_ports;
CREATE TABLE service_routing_old (
    service_id  TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
    port_name   TEXT NOT NULL,
    generated   INTEGER NOT NULL DEFAULT 1,
    label       TEXT UNIQUE,
    public_port INTEGER UNIQUE,
    allow       TEXT NOT NULL DEFAULT '[]',
    PRIMARY KEY (service_id, port_name)
);
INSERT INTO service_routing_old (service_id, port_name, generated, label, public_port, allow)
    SELECT service_id, port_name, generated, label, public_port, allow FROM service_routing;
DROP TABLE service_routing;
ALTER TABLE service_routing_old RENAME TO service_routing;
