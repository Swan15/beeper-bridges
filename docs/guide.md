# Gmail bridge guide

[Set up the bridge](setup.md) before enabling these options. Run commands in the same private directory with the same environment.

## How conversations work

- A new sender can appear without being in your contacts. A DM starts with the sender's name and email subject. The same address keeps its identity across different subjects. Two Gmail thread IDs create separate rooms even when the subjects match.
- Additional people replying in a thread appear under their own names in the same conversation. An email that references a previously imported message in that conversation gets a reply link.
- The bridge skips list and bulk headers, machine senders, auto-replies, and Gmail's Promotions, Social, Updates and Forums categories. These are heuristics. Some personal messages can be missed and some automated messages can get through. A display name does not verify identity. Check the From address in each message.
- The first sync checks the 20 most recent inbox messages. Each minute it reads new messages using [Gmail history](https://developers.google.com/workspace/gmail/api/guides/sync). It stores a checkpoint after delivery and uses the same 20-message window if Gmail expires that checkpoint. Extended downtime can leave a gap. If Beeper ignores one message three times without saving it, the bridge logs its Gmail ID and continues syncing other mail. Temporary failures leave the checkpoint unchanged. Skipped messages stay in Gmail.
- Replies sent directly from the connected Gmail address appear as your own messages in existing conversations. The bridge checks Gmail’s Sent label and reply headers, and requires an earlier received message in that chat. A sent message cannot open a chat. Beeper replies keep their original text and appear once. On first sync, upgrade from an inbox-only version or history expiry, the bridge checks the 20 most recent sent messages for missing replies. Aliases and replies without standard reply headers are skipped.
- Plain text is limited to about 12 KB per email. HTML-only mail uses Gmail's snippet. Open the Gmail link for full content, attachments or older history. Read and archive sync from Beeper is optional. Drafts, edits and deletes are not mirrored.
- Beeper displays a compact preview with paragraph spacing and labeled Outlook file links. The bridge builds the formatted version from escaped plain text and never loads the sender's remote images. When it recognizes an Outlook sign-off, matching sender name, corporate disclaimer and earlier email header, it leaves that section in Gmail and labels the link. This is a heuristic. Check the original for any additional notes.
- After delivering the text, the bridge imports up to six Gmail-hosted PNG, JPEG or GIF images as encrypted pictures in the same chat. Each must be at most 8 MiB and 25 megapixels. It uses inline references and ordinary image attachments, skipping common signature images, nested messages and one-pixel trackers. The selection is heuristic. For incoming mail, the Gmail link remains available if a picture is skipped or fails to load. Image failures do not stop text sync.

## Optional replies

By default only [Gmail read access](https://developers.google.com/workspace/gmail/api/auth/scopes) is requested. To enable real sending, stop the bridge, run `beeper-gmail authorize --send` for the same account, set `network.allow_replies` to true and restart. Choose **Reply** on a received message and send plain text. This immediately emails the single From address. Reply-all, different Reply-To addresses, new conversations and file uploads are unsupported. If delivery is uncertain, check Gmail Sent before retrying.

### Reply name and signature

To personalize email sent from Beeper, edit these optional fields in the existing `network` section of your private config and restart the bridge.

```yaml
    sender_name: Pat Example
    signature: |-
        Pat Example
        Example Co
    signature_html: |-
        <div><b>Pat Example</b><br>Example Co</div>
```

The From address always comes from the authorized Gmail account. The bridge appends the signature to outgoing email only. Leave both signature fields empty to send your text unchanged. For formatted mail, provide both versions. Only use trusted HTML in `signature_html`. The bridge escapes the reply text before adding it to the formatted version. If you paste the exact plain signature at the end of your reply, the bridge sends it once as plain text.

These settings are local to this bridge. Changes to your Gmail web signature do not update them automatically.

## Optional read and archive sync

Stop the bridge and run `beeper-gmail authorize --modify` on the bridge host. Approve the same Gmail account, set `network.sync_read_archive: true` and restart. This requests [Gmail modify access](https://developers.google.com/workspace/gmail/api/auth/scopes), which also permits sending. The separate `allow_replies` switch still controls sending from Beeper. Keep both switches on if you want both features. Both the default and `--send` modes leave Gmail labels unchanged.

The bridge uses the owner's Beeper account data for each Gmail chat. It needs Beeper's owner session (double puppeting), private read marker, archive marker and event ordering. Existing chats start at their current positions on the first scan. After that, the bridge checks for changes, waits 25 seconds after each pass and retries failures independently of email delivery. Large numbers of chats can take longer.

- Reading removes `UNREAD` on newly read incoming emails through your Beeper read position. It sends no email receipt.
- Archiving removes `INBOX` on imported incoming emails through the archived position. Newer and filtered mail stays untouched, so Gmail may still show a conversation containing other inbox messages. If Beeper also advances the read position when archiving, both actions apply.
- This works from Beeper to Gmail only. Unarchiving and marking unread do not reverse Gmail changes. A change undone between scans can be missed. Disable the switch and restart to stop updates. To narrow the Google grant, revoke the existing authorization and reconnect using the desired mode.

## Refresh one old preview

New formatting applies to incoming messages. To update one existing Beeper copy, stop the bridge, run `beeper-gmail reformat '$eventID' -c config.yaml` in the same private working directory with the same environment, then start the bridge again. Substitute the original Matrix event ID, keeping the single quotes. The command checks the account, sender and thread, then edits only the matching unedited incoming message. It skips messages linked as replies. It does not send an email or move the sync checkpoint.

To import pictures from one older standalone message, use `beeper-gmail add-images '$eventID' -c config.yaml` in the same way. It accepts previously reformatted text and leaves that text alone. Once a picture is saved for an email, repeating the command will not import more pictures from it.

## Disconnect

To stop syncing, stop the process. To end Google access, revoke the OAuth grant in your Google account. Logging out of the bridge alone leaves the local Google authorization available.

## A second Gmail account

Repeat [setup](setup.md) with a different unused registration name and directory, for example `sh-gmail-personal`. Keep each account's private directory, account hash, OAuth session, database and encryption keys separate. Use a new shell for each account. Even with separate directories, processes under the same OS user can read each other's files. Use separate OS users for stronger isolation.
