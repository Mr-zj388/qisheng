CREATE TABLE settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    mode INTEGER NOT NULL,
    proxy_address TEXT NOT NULL,
    proxy_username TEXT NOT NULL,
    exceptions TEXT NOT NULL
);

-- ProxyMode.SYSTEM
INSERT INTO settings (id, mode, proxy_address, proxy_username, exceptions)
VALUES (1, 1, '', '', '');
