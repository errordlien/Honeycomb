# Settings that follow a person across Hive apps

Honeycomb, Nectar, Swarm and later Hive apps keep a person's settings in their Matrix account data on their own homeserver. It's private to the account: unlike the Matrix profile, other people can't see it. The server and its admin can, which decides most of the rules below.

[settings-sync-vectors.json](settings-sync-vectors.json) holds test data. Every app checks its own code against it. In Go, `internal/hive` is the implementation.

## Where things are

One account data event per section, of type `net.hive.settings.<section>`:

| Section | Whose |
| --- | --- |
| `shared` | Every app's. Only for settings that mean the same thing in all of them. |
| `nectar`, `honeycomb`, `swarm`, ... | That app's, on every platform. Other apps may read it and must not change it unless the owner documents the setting here. |

An event stays under 48 KB. An app that needs more adds sections, such as `net.hive.settings.swarm.prompts`.

Nectar's older `app.nectar.contacts`, `app.nectar.contacts.shard.N`, `app.nectar.profiles` and its contact names stay where they are.

## Format

```json
{
  "version": 1,
  "entries": {
    "theme": { "value": "dark", "at": 1767100000000, "by": "k3j9x0ab2m5q7r1t" },
    "translateTo": { "at": 1767100000500, "by": "p8d2v6n4c1x3z5l7" },
    "provider/7c9e6679": { "sealed": "...", "keyId": "87290382", "at": 1767100001000, "by": "f4g6h8j1k3l5m7n9" }
  }
}
```

- `at`: when it was changed, in milliseconds since 1970, from 0 to 2^53 - 1.
- `by`: a new random name for each change, 8 to 32 of `a-z0-9`. It settles ties and says nothing about the device.
- `value`: any JSON except fractions, which Matrix doesn't allow. `null`, or neither `value` nor `sealed`, means the setting is back to the app's default.
- `sealed` and `keyId`: an encrypted value, see below.
- Leave out entries whose `at` or `by` is missing or wrong. Keep settings and fields you don't know exactly as they are, because a newer app wrote them. A value you know the name of but can't use counts as not set, and stays stored.
- A `version` above 1 means the format changed: don't use the section, and never write it.

## Joining two copies

For each setting the entry with the greater `at` wins, then the greater `by` (compared as text). Everything else is kept from both. The order doesn't matter, and doing it twice changes nothing.

A change gets `at = max(now, at of the entry it replaces + 1)`, so it wins even over a device whose clock is ahead.

## Reading and writing

Account data has no "only if unchanged", so two devices writing at once can overwrite each other. Each app therefore keeps its own copy of the sections it uses, per Matrix account:

1. **A change here:** put it in the copy, then get the event from the server, join, and store the result if it differs from what the server had.
2. **Anything new from the server:** join it into the copy and apply what changed. If the copy still has something the server lacks, store the joined version after a random wait of a few seconds. That's how an overwritten change comes back.

Get the event from the server itself (`GET /_matrix/client/v3/user/{userId}/account_data/{type}`, 404 means nothing stored) before writing. A client library's copy can be behind, and just after sign-in it's empty. If the server can't be reached, don't write; try again later.

An app that keeps no copy, like Honeycomb, reads the event back after writing and starts again if its change is gone.

**First time on a device:** what the server has wins. Settings the server doesn't have, and that the person changed from the default on this device, are added. Skip the adding if the device synced with another account before: one account's settings don't belong in another's.

**Sign-out or turning sync off:** delete the copy. The settings stay on the device as they are.

Each device has a switch for syncing, on by default. The switch itself isn't synced.

## What may sync, and how

Assume the server can read and change every plain `value`. So a setting is one of three kinds, and the app fixes which:

1. **Plain:** harmless if the server reads it or changes it, like the theme.
2. **Sealed:** secrets, and anything that would do harm if the server changed it. The address a key is sent to belongs in the same sealed value as the key: with a plain address, the server could have the key sent to itself. A tool server's address and an AI's instructions are sealed for the same reason. **Ignore an entry without `sealed` for a setting that's meant to be sealed**, whether it has a plain `value` or nothing at all. To put such a setting back to its default, store a sealed `null`.
3. **Not synced:** what's about one device (app lock, folders, downloads, notification permissions, a `localhost` address unless its entry names the devices it's for), and whatever loosens a protection against the server itself, like Nectar's link previews in encrypted chats.

Names of entries are always readable. Use random ids for things people name.

Settings of the server and its bridges are the admin's and never go here.

## Sealed values

All sealed values of an account use one 32-byte random **settings key**.

- `sealed` = unpadded base64 of a random 12-byte nonce followed by the AES-256-GCM output (ciphertext, then the 16-byte tag). A new nonce every time.
- The plaintext is the value as UTF-8 JSON.
- The additional data ties it to its place and time. It's these six, joined with `\n`: `net.hive.settings`, the Matrix user ID, the event type, the entry's name, `at` in decimal, `by`.
- `keyId` = the first 8 hex characters of SHA-256 of the settings key.

Entries that don't open, or have another `keyId`, stay as they are and count as not set. Joining never needs the key.

"Not set" is not "removed". Only an entry that opens may change or remove a sealed setting on a device. When a newer entry is ignored or doesn't open, the device keeps using the value it last opened, so it has to keep that value apart from its replica. Otherwise anyone who can write to the account could remove someone's keys from all their devices with a later, empty or unreadable entry.

### Where the settings key is

In Matrix [secret storage](https://spec.matrix.org/latest/client-server-api/#secret-storage) under the name `net.hive.settings.key`, as the unpadded base64 text of its 32 bytes, encrypted with `m.secret_storage.v1.aes-hmac-sha2` for the account's default key. That's the key the person's **recovery key** opens, the same one Nectar and Element ask for.

A device gets it in one of these ways:

- **The person enters their recovery key.** Check it against the key description's `mac` first. Then open the self-signing key with it and try the entry [for verified devices](#without-the-recovery-key) first: a key there is the one to use, and is stored in secret storage too if it's missing or different. Otherwise, if `net.hive.settings.key` isn't in the account data (404 from the server, not from a cache), make a settings key and store it, then read it back and use the one that's there, in case another device was quicker. Don't keep the recovery key.
- **A device that has it sends it** over a connection that's already end-to-end encrypted between the person's own devices, like a Swarm link, after the person agrees.
- **A verified device opens it** with the account's signing key, see [below](#without-the-recovery-key).

Keep it where the device keeps its other secrets (Android Keystore, Windows DPAPI). Delete it at sign-out.

If the account has no default secret storage key, the person has to set up recovery in Nectar or Element first. If `net.hive.settings.key` exists but isn't encrypted for the current default key, the recovery key was replaced: a device that still has the settings key asks for the new recovery key and stores it again. With no such device left, start over with a new settings key; the old sealed entries can't be opened any more. First try the entry for verified devices below, which survives a new recovery key: if it opens, that's still the settings key, so store it again for the new recovery key. Starting over replaces that entry too. Never replace a settings key without telling the person that.

#### Without the recovery key

A verified device can get the settings key another way. When Matrix devices verify each other, they share the account's signing keys (`m.cross_signing.self_signing` and so on) between them. The settings key is also kept closed with that key, in account data of type `net.hive.settings.key.devices`:

```json
{ "version": 1, "keyId": "87290382", "sealed": "<unpadded base64>" }
```

- The sealing key is HKDF-SHA-256 of the 32-byte private self-signing key, with no salt, the info `net.hive.settings.key` and 32 bytes of output.
- `sealed` is a 12-byte nonce, then AES-256-GCM of the 32-byte settings key with its tag. The additional data is `net.hive.settings.key`, a line feed and the user ID.
- Only take a self-signing key from the Matrix library once this device is verified, or from secret storage with the recovery key. Never keep it anywhere else.
- **If this entry opens, it's the settings key to use**, also over the one in secret storage. If it's missing or doesn't open, a device that has both keys stores it. If there's no settings key anywhere, a verified device may make one, and then reads it back in case another was quicker.
- If the entry's `version` is higher, leave it alone.

So the recovery key still opens everything, because it opens the self-signing key in secret storage.

A device that was signed out had the key. If it was lost or stolen, change the secrets themselves, like API keys.

## Settings

### `shared`, all plain

| Name | Value |
| --- | --- |
| `theme` | `"system"`, `"light"` or `"dark"` |

### `nectar`, all plain

| Name | Value |
| --- | --- |
| `sendReadReceipts` | true or false |
| `sendTypingNotifications` | true or false |
| `showLinkPreviews` | true or false. Turned on from elsewhere, it turns previews in encrypted chats off on that device. |
| `autoEmoji` | true or false |
| `groupLinkedContacts` | true or false |
| `chatListSort` | `"recent"`, `"unread"`, `"nameAscending"`, `"nameDescending"`, `"oldest"` |
| `translateTo` | A language code. Not set follows the device. |

### `swarm`

Swarm's own to define. By the rules above its providers, tool servers and instructions are sealed. So are these:

| Name | Value |
| --- | --- |
| `provider/<id>` | `name`, `url` and `key`. `on` lists the ids of the devices that can reach a local one; empty means any, which only works for an address that isn't `localhost`, and missing means an older Swarm wrote it, so keep what you had. A `localhost` address needs at least one device in `on`, and is never used on any other. Leave out an entry that has none. `onAt` has when each device was last added, or as a negative number, taken out: join it per device, so two devices changing it at once don't undo each other. `was` lists ids this provider had before it was merged with its double, and only grows. |
| `hidden/<provider id>` | Models to leave out of pickers: the ones in `names`, or if `all` is true, every one except those. |
| `work/resting` | true while the person has all background work paused: watches, tasks, threads, coordinators and reading for memory. Every device and the server keep to it. Not set means nothing is paused. |
