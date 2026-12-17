# Privacy and security

Use separate private directories, databases, encryption keys and Beeper registrations for each bridge. Both processes see plaintext and require encryption between the bridge and your clients. Keep rooms private. Disconnecting leaves existing copies in Beeper.

## Basecamp

Basecamp CLI manages the dedicated `beeper-pings` profile. It requests full access for replies. The grant extends beyond private Pings. Protect the desktop keyring, any local CLI credentials file and the bridge working directory. The homeserver can see conversation titles, member names and numeric workspace, person and conversation IDs.

Messages typed in an existing Ping post immediately as you, including to groups. Check the participants first. Stop the service and [sign out of the dedicated CLI profile](cmd/beeper-basecamp/README.md#disconnect) to disconnect.

## Gmail

Run one bridge per mailbox on a computer you trust. The process has access to readable messages, attachments, Google credentials and Beeper registration data. Filters decide which mail to copy after the bridge has access to the mailbox. A sender name or a matching address does not prove anyone's identity.

### Where email goes

The bridge reads Gmail and sends selected messages and images to your private Beeper rooms. It requires encryption between the bridge and your clients. The bridge itself sees plaintext. Keep rooms private and never invite other people.

Your homeserver can see room metadata. That can include email subjects, sender names and email addresses used as display names. Account and sender IDs use unsalted SHA-256 hashes of lowercase addresses. Someone who sees those IDs can test guesses about the addresses. Use this bridge only if you trust the homeserver with that information.

### What to protect

- Treat the entire working directory as confidential. The registration, configuration, database, encryption keys and Google refresh token can grant access to your accounts or messages. Protect backups too.
- Keep OAuth client credentials in a password manager. Keep browser sign-in URLs, terminal output and logs private.
- Replies send real email immediately. Check the sender address before replying, especially in a group. Gmail modify access also allows sending, even when the bridge's reply feature is off.

Stop the bridge and [revoke Google access](https://myaccount.google.com/connections) to end its Gmail access. Disconnecting does not erase copies already in Beeper. If a Beeper registration was exposed, contact [Beeper support](https://help.beeper.com/) about revoking it.

## Reporting a problem

[Report security issues privately](https://github.com/Swan15/beeper-bridges/security/advisories/new). Use fictional addresses and synthetic examples. Leave out credentials, live configuration, databases, logs, message links and real mail.
