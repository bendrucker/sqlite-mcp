# Inventory views

Prefer these views to the tables beneath them. Their columns are stable.

- `items`: one row per item. `item_id` (text), `name`, `created_on` (`YYYY-MM-DD`), `count` (integer), `bin`.
- `item_fields`: one row per field value. `item_id`, `field` (the field's name), `text` (the value as typed), `number` (the value as a number, or 0 when it isn't one).
