-- Two sets for the browser tests, without the catalog and its pictures.
BEGIN;
INSERT INTO locations (name, name_key) VALUES ('Keller', 'keller'), ('Kinderzimmer', 'kinderzimmer');
INSERT INTO sets (set_num, name, year, theme, num_parts, img_url, location_id, condition, added_at) VALUES
	('demo-1', 'Burg mit einem ziemlich langen Namen', 1984, 'Demo / Burg', 34, '', 1, 'built', now()),
	('demo-2', 'Zug', 2022, 'Demo / Bahn', 5, '', NULL, 'sealed', now());
INSERT INTO instruction_searches VALUES ('demo-1', 'none', now()), ('demo-2', 'none', now());
INSERT INTO part_imports VALUES ('demo-1', now()), ('demo-2', now());
INSERT INTO set_figs VALUES ('demo-1', 'fig-demo', 'Ritter', '', 2);
INSERT INTO set_parts (set_num, fig_num, part_num, color_id, name, color, rgb, img_url, quantity) VALUES
	('demo-1', '', '3001', '4', 'Brick 2 x 4', 'Red', 'C91A09', '', 12),
	('demo-1', '', '3003', '4', 'Brick 2 x 2', 'Red', 'C91A09', '', 6),
	('demo-1', '', '3001', '1', 'Brick 2 x 4', 'Blue', '0055BF', '', 8),
	('demo-1', '', '3020', '15', 'Plate 2 x 4', 'White', 'FFFFFF', '', 4),
	('demo-1', 'fig-demo', '973', '4', 'Torso', 'Red', 'C91A09', '', 2),
	('demo-1', 'fig-demo', '3626', '14', 'Head', 'Yellow', 'F2CD37', '', 2),
	('demo-2', '', '3001', '0', 'Brick 2 x 4', 'Black', '05131D', '', 5);
-- Without these the pages would wait for the real catalog.
INSERT INTO meta VALUES ('catalog_updated_at', to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')) ON CONFLICT DO NOTHING;
INSERT INTO elements VALUES ('3001', '0', '300126') ON CONFLICT DO NOTHING;
COMMIT;
