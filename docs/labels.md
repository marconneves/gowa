# WhatsApp Business labels

GOWA keeps a per-device store of the account's WhatsApp labels and lets you create, edit, delete and apply them
over REST and MCP. Everything goes through WhatsApp's app state (the same mechanism the official WhatsApp Web uses),
so a change made here shows up on the phone and other linked devices, and a change made on the phone reaches the
store and the webhook.

whatsmeow, the underlying library, provides the protocol pieces (`appstate.IndexLabelEdit`, `IndexLabelAssociationChat`,
`IndexLabelAssociationMessage`, `Client.SendAppState`, `Client.FetchAppState`, `EmitAppStateEventsOnFullSync`); it does
not store labels. GOWA stores them.

## What is stored

Per device (the logged-in account's JID), in the chat storage database:

| Table              | Content                                                                                   |
|--------------------|-------------------------------------------------------------------------------------------|
| `labels`           | `label_id`, `name`, `color` (palette index), `predefined_id`, `type`, `order_index`, `is_active`, `is_immutable` |
| `label_chats`      | label ↔ chat. The chat key is the one WhatsApp used (phone JID, LID or group JID)          |
| `label_messages`   | label ↔ message (`chat_jid`, `message_id`)                                                |
| `label_sync_state` | when the device's labels were last rebuilt from a full fetch                              |

Deleted labels are removed with their associations. Removing a device (`DELETE /devices/:id`) removes its rows.

Reads resolve LIDs: a chat stored under `…@lid` is reported with the phone JID the device's LID store maps it to,
plus the LID in `lid`/`chat_lid`.

## How the store is filled

1. **Live changes.** Every `label_edit`, `label_jid` and `label_message` app state mutation the device receives is
   applied to the store, whatever the webhook settings.
2. **Initial load (automatic sync).** whatsmeow does not emit events for the full app state sync that follows
   pairing, so labels that existed before pairing would never arrive. GOWA therefore runs one full sync per device:
   - when the initial `regular` collection sync completes (`AppStateSyncComplete`), and
   - 15 s after a connection, for devices paired before this feature existed,

   but only while the device has no `label_sync_state` row. Once it succeeds, later connections skip it. It re-fetches
   the `regular` collection with `FetchAppState(regular, fullSync=true)` and `EmitAppStateEventsOnFullSync` set for
   that call only, rewrites the store from the replayed records, prunes rows the fetch no longer has, and records the
   time. It does not send webhooks for the replayed records. A failure is logged and retried on the next connection.
   Turn it off with `WHATSAPP_LABEL_AUTO_SYNC=false` (or `--label-auto-sync=false`).
3. **Manual sync.** `POST /user/my/labels/sync` (MCP `whatsapp_label` `sync`) does the same on demand and returns the
   labels. Use it after restoring a backup or if the store looks out of date.

A full fetch is read-only on WhatsApp's side, but it downloads the whole `regular` collection; avoid calling it in a loop.
WhatsApp may rate-limit app state fetches (whatsmeow reports `ErrAppStateRateLimited`).

## REST API

All routes are device-scoped (`X-Device-Id` header or `device_id` query). Writes need a **WhatsApp Business** account.

| Method | Route                                   | Body / query                                   | What it does                         |
|--------|-----------------------------------------|------------------------------------------------|--------------------------------------|
| GET    | `/user/my/labels`                       |                                                | List labels with `chat_count`        |
| POST   | `/user/my/labels/sync`                  |                                                | Rebuild the store from WhatsApp      |
| POST   | `/user/my/labels`                       | `{"name":"VIP","color":3}`                     | Create a label                       |
| POST   | `/user/my/labels/:label_id/update`      | `{"name":"VIP customer"}` and/or `{"color":5}` | Rename and/or recolor                |
| POST   | `/user/my/labels/:label_id/delete`      |                                                | Delete                               |
| GET    | `/user/my/labels/:label_id/chats`       |                                                | Chats carrying the label             |
| GET    | `/user/my/labels/:label_id/messages`    |                                                | Messages carrying the label          |
| GET    | `/chat/:chat_jid/labels`                |                                                | Labels of a chat                     |
| POST   | `/chat/:chat_jid/label`                 | `{"label_id":"13","labeled":true}`             | Put (`true`) / take off (`false`)    |
| GET    | `/message/:message_id/labels`           | `?phone=6289…`                                 | Labels of a message                  |
| POST   | `/message/:message_id/label`            | `{"phone":"6289…","label_id":"13","labeled":true}` | Put / take off a message label   |

Errors:

| Case                                  | HTTP | `code`                 |
|---------------------------------------|------|------------------------|
| Account is not WhatsApp Business      | 403  | `NOT_BUSINESS_ACCOUNT` |
| Color outside 0–19, blank name, missing `labeled`, nothing to update | 400 | `VALIDATION_ERROR` |
| Unknown label (not in the store)      | 404  | `NOT_FOUND`            |
| Immutable label edited/deleted        | 400  | `VALIDATION_ERROR`     |

Reads (`GET`) work for any account: the WhatsApp consumer app's chat lists use the same records.

### Business detection

An account is treated as Business when whatsmeow stored a business name at pairing, or the primary device platform is
`smba`/`smbi` (WhatsApp Business on Android/iOS). Otherwise GOWA asks WhatsApp once for the account's own business
profile and caches the answer per process; a consumer account has none.

### Colors

`color` is an index into the WhatsApp Business palette (0–19), not RGB. The index→color mapping is not published by
WhatsApp or whatsmeow; read the colors from the phone if you need to show them.

### IDs and ordering

New labels get the next numeric ID after the highest stored one and are placed after the existing labels. Before
creating, GOWA pulls the latest app state so a label just created on the phone is counted. A label deleted elsewhere is
dropped from the store, so its ID can be reused; WhatsApp treats the new label as a fresh one.

Edits resend the whole stored label (order, predefined ID, type) with the new name/color, because an app state `SET`
replaces the full value on every device.

### Chat keys (phone JID vs LID)

WhatsApp keys a user chat's label either by phone JID or by LID. When labeling, GOWA writes under the key the label is
already stored under; otherwise under the LID once the account's chats moved to LIDs (`LIDMigrationTimestamp` set),
or the phone JID before that. Unlabeling sends the change for every key the label is stored under.

### Message key

A message label is indexed by chat, message ID, from-me flag and (in groups) the sender. GOWA reads these from the
stored message; when the message is not stored it falls back to treating short IDs (≤ 22 chars, the ones GOWA
generates) as own messages, like `/message/:id/star`.

## MCP

Tool `whatsapp_label`, actions: `list`, `sync`, `create`, `update`, `delete`, `label_chat`, `unlabel_chat`,
`chat_labels`, `label_chats`, `label_message`, `unlabel_message`, `message_labels`, `label_messages`. Arguments:
`label_id`, `name`, `color`, `chat_jid`, `message_id`, optional `device_id`.

## Webhooks

`label.edit` and `label.association` (chat and message), with the label name and color. See
[webhook payloads](./webhook-payload.md#label-events). Changes made through the API are echoed back as webhooks too.

## Limits and risks

- Writes depend on the app state keys and version being in sync. whatsmeow retries once on a 409 conflict; other
  errors are returned (500) and the store is left unchanged. If writes keep failing, run `POST /user/my/labels/sync`.
- Spread bulk relabeling over time: thousands of patches at once can trigger rate limits.
- Verified against whatsmeow `v0.0.0-20261125185702-10b99a98616e` (`appstate/encode.go`, `appstate.go`,
  `types/events/appstate.go`). The message-label index with a real from-me flag and group sender, the full
  `label_edit` value on edits, and the LID-first chat key follow WhatsApp Web's app state conventions but are not
  covered by whatsmeow's own builders (which send `"0","0"` and only name/color/deleted).
