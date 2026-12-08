ALTER TABLE traffic_monthly ADD COLUMN last_boot_id TEXT NOT NULL DEFAULT '';

UPDATE traffic_monthly
SET last_boot_id = COALESCE(
  (SELECT CASE WHEN json_valid(static_info) THEN json_extract(static_info, '$.boot_id') END
   FROM servers WHERE servers.id = traffic_monthly.server_id),
  ''
)
WHERE period = (SELECT MAX(period) FROM traffic_monthly t2 WHERE t2.server_id = traffic_monthly.server_id);
