ALTER TABLE nodes
    ADD COLUMN cpu_utilization REAL
    CHECK (cpu_utilization IS NULL OR (cpu_utilization >= 0 AND cpu_utilization <= 1));

ALTER TABLE nodes
    ADD COLUMN active_connections INTEGER
    CHECK (active_connections IS NULL OR active_connections >= 0);
