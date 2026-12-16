-- materialize max_rows=5000
-- One row per item, with the fields every item has as columns.
SELECT
  CAST(i.id AS TEXT) AS item_id,
  i.name,
  date(i.created) AS created_on,
  (SELECT CAST(number AS INTEGER) FROM item_fields f WHERE f.item_id = CAST(i.id AS TEXT) AND f.field = 'Count') AS count,
  (SELECT text FROM item_fields f WHERE f.item_id = CAST(i.id AS TEXT) AND f.field = 'Bin') AS bin
FROM item i
