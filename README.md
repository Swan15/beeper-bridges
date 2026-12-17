# Beeper bridges

Run Gmail, Basecamp or both on your own Linux computer. Each bridge has its own executable, account setup, private files and Beeper registration.

| Bridge | What appears in Beeper | Sending |
| --- | --- | --- |
| [Gmail](docs/setup.md) | One conversation per personal email thread | Read-only by default, optional replies |
| [Basecamp](cmd/beeper-basecamp/README.md) | Private one-to-one and group Pings | Text replies enabled |

## Basecamp Pings

Keep private conversations in Beeper without importing project Campfires or message boards. The first sync brings in up to 15 messages per active Ping. Sending text posts to Basecamp as you. The CLI requests full access for replies.

**[Set up Basecamp on Linux](cmd/beeper-basecamp/README.md)** · [Privacy](SECURITY.md#basecamp)

## Gmail

Turn personal email into Beeper chats. Each Gmail thread gets its own conversation, and a new sender can reach you without being in your contacts.

**[Set up Gmail on Linux](docs/setup.md)** · [Replies and sync options](docs/guide.md) · [Privacy](SECURITY.md)

Imagine Sam emails you about lunch and then starts another thread about a trip. You get two chats, **Sam · Lunch on Friday?** and **Sam · Train tickets**. If Jo replies about lunch, Jo joins the lunch chat. Your reply from Gmail appears there too.

- Keep newsletters, notifications and most automated mail out of chat. You can also limit the bridge to specific senders.
- See text previews and supported images in Beeper. Incoming messages link back to Gmail.
- Start read-only. Optionally reply with your name and signature, or sync reads and archives from Beeper to Gmail.

### Before you connect Gmail

This is an independent, self-hosted project built with [mautrix-go](https://github.com/mautrix/go) and the Gmail API. You'll need an existing Beeper account, your own Google OAuth client and a computer that stays awake. This project is independent of Beeper, Google and Basecamp.

The first sync checks the latest **20 inbox messages** and looks for replies among your **20 most recent sent messages**. The bridge checks for changes about once a minute. Filtering can miss people or let automated mail through. Keep Gmail handy for complete history, attachments and anything important.

**Read-only still copies email into Beeper.** Google grants mailbox-wide read access. Message bodies are encrypted between Beeper clients and the bridge, but the homeserver can see room metadata including names and subjects. [Read about the data involved](SECURITY.md) before connecting.

## Try the code without an account

With Go 1.26 or newer, CGO enabled, Python 3 and a C compiler, run these commands from the checkout. The tests use synthetic mail and local test servers.

```sh
go test -race -tags goolm ./...
go vet -tags goolm ./...
go build -trimpath -tags goolm -o beeper-gmail .
./beeper-gmail --version
go build -trimpath -tags goolm -o beeper-basecamp ./cmd/beeper-basecamp
./beeper-basecamp --version
python3 cmd/beeper-basecamp/test_sign_in.py
```

## Contributing

Bug reports and pull requests are welcome. Include the version, expected behaviour and a small example using invented data. Please keep real emails, screenshots, configuration and logs private. Run the checks above before submitting code.

## License

The code and documentation in this repository use the [MIT License](LICENSE). Dependencies retain their own licenses.
