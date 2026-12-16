-- Synthetic rows that exercise the views' decoding.
INSERT INTO item VALUES (1, 'Tubeless tire 700x28', '2024-03-01', NULL), (2, 'Quick link 12s', '2024-03-02', NULL);
INSERT INTO attribute VALUES (1, 'Count'), (2, 'Bin');
INSERT INTO item_value VALUES (1, 1, '3'), (1, 2, 'A1'), (2, 1, '10'), (2, 2, 'B4');
