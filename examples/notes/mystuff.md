# MyStuff2 Pro inventory

Items are rows in `item`. Their attribute values live in `item_value`, keyed by
`attribute`; join through `attribute.name` to read a field such as a count.
Lists are `item_list` and `item_list_item`; locations are `location`.
Photos are files beside the database, not rows.

The app syncs through CloudKit, so a write here would never reach your other
devices. This server never writes.
