-- Detail samples and their hourly/daily rollups. Samples are stored as one row
-- per time and source with a JSON map of metric values: it keeps rows compact,
-- keeps cell metrics out of a schema with 60+ nullable columns, and lets the
-- detail query decode only the bounded range it asked for.
CREATE TABLE samples (
    at      INTEGER NOT NULL, -- unix milliseconds UTC
    source  TEXT NOT NULL,    -- inverter | bms
    origin  TEXT NOT NULL,    -- real | simulator
    payload TEXT NOT NULL,    -- JSON object: metric ID -> value
    PRIMARY KEY (at, source)
) STRICT;

CREATE INDEX idx_samples_at ON samples(at);

-- Energy columns are NULL when the driver did not provide the metrics needed
-- to compute them; 0 means a measured zero.
CREATE TABLE hourly_summary (
    hour_start             INTEGER NOT NULL, -- unix seconds UTC
    origin                 TEXT NOT NULL,
    samples                INTEGER NOT NULL DEFAULT 0,
    gaps                   INTEGER NOT NULL DEFAULT 0,
    grid_outage_seconds    REAL NOT NULL DEFAULT 0,
    soc_min                REAL,
    soc_max                REAL,
    production_wh          REAL,
    consumption_wh         REAL,
    battery_charge_wh      REAL,
    battery_discharge_wh   REAL,
    grid_import_wh         REAL,
    metric_stats           TEXT NOT NULL,
    PRIMARY KEY (hour_start, origin)
) STRICT;

CREATE TABLE daily_summary (
    day_start              INTEGER NOT NULL, -- unix seconds UTC
    origin                 TEXT NOT NULL,
    samples                INTEGER NOT NULL DEFAULT 0,
    gaps                   INTEGER NOT NULL DEFAULT 0,
    grid_outage_seconds    REAL NOT NULL DEFAULT 0,
    soc_min                REAL,
    soc_max                REAL,
    production_wh          REAL,
    consumption_wh         REAL,
    battery_charge_wh      REAL,
    battery_discharge_wh   REAL,
    grid_import_wh         REAL,
    metric_stats           TEXT NOT NULL,
    PRIMARY KEY (day_start, origin)
) STRICT;
