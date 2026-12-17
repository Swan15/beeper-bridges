# Set up Gmail for Beeper on Linux

Use Bash on a computer with a browser. This guide starts with a new read-only bridge. Read [what gets copied](../SECURITY.md) first.

## 1. Build the bridge

Install Git, Go 1.26 or later, GCC and the C development headers for SQLite. On Fedora the packages are `git golang gcc glibc-devel`. Leave CGO enabled. Install [bbctl](https://github.com/beeper/bridge-manager/releases) for your CPU on your PATH.

```bash
git clone https://github.com/Swan15/beeper-bridges.git
cd beeper-bridges
go build -trimpath -tags goolm -o beeper-gmail .
export PATH="$PWD:$PATH"
beeper-gmail --version
```

Keep this terminal open. The PATH change only lasts for this shell.

## 2. Create a private Beeper registration

Use your existing Beeper account. If the CLI says it cannot register new accounts, check the email address you use in the Beeper app. Sign in there first.

```bash
bbctl login
bbctl whoami
```

Check that the account is yours and choose an **unused** bridge name starting with `sh-`. Replace `sh-gmail` throughout this guide if it appears in the list. Reusing a registration can disconnect an existing bridge.

```bash
umask 077
mkdir -p "$HOME/.local/state/beeper-bridges"
mkdir "$HOME/.local/state/beeper-bridges/sh-gmail" &&
  cd "$HOME/.local/state/beeper-bridges/sh-gmail" &&
  bbctl config --type bridgev2 --output registration.yaml sh-gmail &&
  beeper-gmail configure
```

Stop if any step fails. For a failed sign-in, fix it before trying to generate a registration. If you already have a valid `registration.yaml`, run only `beeper-gmail configure` in that private directory. It reads [bbctl's bridgev2 config](https://github.com/beeper/bridge-manager#3rd-party-bridgev2-based-bridges), requires one admin, enables encryption, generates a local encryption key and creates `config.yaml` without overwriting an existing file. Keep both files private.

Check that `network.owner` in `config.yaml` matches your Beeper ID. To limit imports before first sync, set `approved_only: true` and list exact addresses under `approved_senders` in the existing `network` section. Automated-mail filters still apply.

## 3. Connect Google

Enable the [Gmail API](https://developers.google.com/workspace/gmail/api/quickstart/go) in your own Google Cloud project. Configure the consent screen, add your account as a test user if applicable, and create a [Desktop app OAuth client](https://developers.google.com/identity/protocols/oauth2/native-app). Keep the client ID and secret in your password manager. External apps in Testing can require [reauthorization after seven days](https://developers.google.com/identity/protocols/oauth2#expiration).

Run these commands in the private directory. The prompts keep credentials out of shell history. Use the primary Gmail address Google reports for the account. Its hash pins the bridge to that mailbox.

```bash
umask 077
export XDG_CONFIG_HOME="$PWD/google"
read -r -p 'Primary Gmail address: ' address
printf '%s' "${address,,}" | sha256sum | cut -d' ' -f1 > login-id
BEEPER_GMAIL_LOGIN_ID="$(cat login-id)" || exit 1
export BEEPER_GMAIL_LOGIN_ID
[[ "$BEEPER_GMAIL_LOGIN_ID" =~ ^[a-f0-9]{64}$ ]] || exit 1
read -rs -p 'Google client ID: ' GOOGLE_CLIENT_ID; echo
read -rs -p 'Google client secret: ' GOOGLE_CLIENT_SECRET; echo
export GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET
BEEPER_GMAIL_FRESH=1 beeper-gmail authorize
```

Open the printed link on this same computer within five minutes. The callback listens on loopback. After consent, wait for the terminal to confirm success. The Google session lives in `google/beeper-gmail/refresh-token` under the private directory. Fresh mode refuses to replace an existing token.

## 4. Start importing

```bash
beeper-gmail connect-owner -c config.yaml
```

This signs the configured owner into the bridge and starts syncing immediately. Keep the process running and the computer awake. Check Beeper for a recent personal inbox message. A quiet terminal is normal. If nothing appears, check the [filters and first-sync limits](guide.md#how-conversations-work). Stop with Ctrl+C.

## Restart

In a new Bash terminal, adjust the checkout path and instance name as needed. Use the same Google client. After the first login the bridge resumes automatically.

```bash
export PATH="/absolute/path/to/beeper-bridges:$PATH"
cd "$HOME/.local/state/beeper-bridges/sh-gmail" || exit 1
umask 077
export XDG_CONFIG_HOME="$PWD/google"
BEEPER_GMAIL_LOGIN_ID="$(cat login-id)" || exit 1
export BEEPER_GMAIL_LOGIN_ID
[[ "$BEEPER_GMAIL_LOGIN_ID" =~ ^[a-f0-9]{64}$ ]] || exit 1
read -rs -p 'Google client ID: ' GOOGLE_CLIENT_ID; echo
read -rs -p 'Google client secret: ' GOOGLE_CLIENT_SECRET; echo
export GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET
beeper-gmail -c config.yaml
```

If your Google grant expires, stop the process, run `beeper-gmail authorize` again with the same account and permissions, then restart. Use fresh mode only for first setup. Close this shell when finished to clear its environment.

See the [guide](guide.md) for replies, signatures, read and archive sync, additional accounts and how to disconnect.
