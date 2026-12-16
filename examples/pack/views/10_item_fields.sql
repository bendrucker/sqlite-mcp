-- One row per field value, in long form.
SELECT
  CAST(v.item_id AS TEXT) AS item_id,
  a.name AS field,
  v.value AS text,
  CAST(v.value AS REAL) AS number
FROM item_value v
JOIN attribute a ON a.id = v.attribute_id
