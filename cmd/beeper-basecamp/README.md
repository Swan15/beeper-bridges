# Basecamp Pings for Beeper

Bring existing one-to-one and group [Basecamp Pings](https://github.com/basecamp/bc-api/blob/master/sections/pings.md) into Beeper. Each active Ping gets a private chat. **Sending text in that chat immediately posts it to Basecamp as you.** Use Reply on a specific message to quote it.

The bridge imports up to 15 recent messages per active Ping when it first sees it. It checks for changes about 45 seconds after each pass and catches up after downtime. If Beeper ignores a message three times, the bridge skips it. Check Basecamp for complete history. Uploads link back to Basecamp. Project Campfires, message boards, new conversations, file transfers, edits and deletions are outside this version. If delivery is uncertain, check the Ping in Basecamp before retrying.

## Before signing in

This is a separate Linux program. Gmail is optional. Use one workspace, one Beeper owner and a fresh Beeper registration. You need a desktop browser for sign-in, an existing Beeper account and a computer that stays awake.

The dedicated Basecamp CLI profile requests **full access** so you can reply. That grants more access than Pings alone. The bridge uses the profile and private Ping endpoints. It checks your identity and compares the Basecamp participants with Beeper room members before sending. If they differ or the check fails, replies are blocked. Check the Ping in Basecamp before trying again. The CLI handles authorization and refresh. Keep the desktop keyring available. Without it the CLI may store credentials in a user-only file.

Only continue if you want all active Pings in that workspace copied into Beeper. Encryption is required. The homeserver can see metadata such as names and numeric IDs. Keep the chats private. Read the [privacy notes](../../SECURITY.md#basecamp) first.

## 1. Build on Linux

Install Git, Go 1.26 or newer, a C compiler, Python 3 and systemd. Leave CGO enabled. Put the Linux binaries for [Basecamp CLI v0.32.0](https://github.com/basecamp/basecamp-cli/releases/tag/v0.32.0) and [bbctl](https://github.com/beeper/bridge-manager/releases) in `~/.local/bin` as `basecamp` and `bbctl`. Make both executable. Reserve the CLI profile name `beeper-pings` for this bridge.

From the root of a [checkout](https://github.com/Swan15/beeper-bridges), run these commands in Bash. Use a fresh install if the service or state directory already belongs to a different bridge.

```bash
export PATH="$HOME/.local/bin:$PATH"
basecamp --version
go build -trimpath -tags goolm -o beeper-basecamp ./cmd/beeper-basecamp
install -Dm755 beeper-basecamp "$HOME/.local/bin/beeper-basecamp"
install -Dm644 cmd/beeper-basecamp/beeper-basecamp.service "$HOME/.config/systemd/user/beeper-basecamp.service"
beeper-basecamp --version
```

## 2. Choose a workspace

Run the helper from the checkout. Sign in with your own Basecamp account in the browser. If prompted, choose the workspace to import.

```bash
./cmd/beeper-basecamp/sign-in
```

Wait for the success message with the number of Pings. The script saves your workspace and person IDs in `~/.local/state/beeper-basecamp/selection`. It refuses to overwrite a different pairing. No message is sent during sign-in.

## 3. Register with Beeper

```bash
bbctl login
bbctl whoami
```

Check that the account is yours and that `sh-basecamp` is unused. If taken, choose another unused name starting with `sh-` for the last argument to `bbctl config`. Register once. Reusing a registration could disconnect another bridge.

```bash
umask 077
cd "$HOME/.local/state/beeper-basecamp" || exit 1
bbctl config --type bridgev2 --output registration.yaml sh-basecamp &&
  beeper-basecamp configure
```

Stop if a step fails. If you already have a valid registration file, run just `beeper-basecamp configure`. It creates a private `config.yaml` with a fresh encryption key and refuses to replace an existing config. Check that `network.owner` matches your Beeper ID before starting.

## 4. Start importing

Run this in the same private directory. The marker connects the owner on first start. The bridge removes it once connected.

```bash
systemctl --user daemon-reload
touch connect-owner
systemctl --user enable --now beeper-basecamp.service
systemctl --user status beeper-basecamp.service
```

Check for your private Pings in Beeper. The service runs under your Linux user and may stop when you log out. It discards terminal logs for privacy. If sign-in expires and automatic renewal fails, stop the service and run `"$HOME/.local/bin/basecamp" --profile beeper-pings auth login --local --scope full`. Repeat step 2 with the same account and restart the service. Keep the existing config, registration and database.

## Disconnect

Stop the service, then sign out of the dedicated profile to remove local CLI access.

```bash
systemctl --user disable --now beeper-basecamp.service
"$HOME/.local/bin/basecamp" --profile beeper-pings auth logout
```

Disconnecting leaves existing copies in Beeper.
