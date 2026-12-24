# Set up Earshot with one command

`earshot setup` installs or updates Earshot for the current user, with
everything it needs, and starts it. The Mac needs no Python, Homebrew, FFmpeg or
developer tools. Other apps can run it for their users: see
[For apps](#for-apps).

```sh
./earshot setup
```

It needs Apple silicon, macOS 14 or later, a logged-in user, and about 2.2 GB of
free disk space. It downloads 77 MB of Python and packages, and the speech model
of 1.61 GB. Everything has a pinned size and SHA-256. It never asks for a
password.

| What | Where |
|---|---|
| Program, Python, tokens | `~/Library/Application Support/Earshot/` |
| Model | `~/.cache/earshot/models/` |
| LaunchAgent | `~/Library/LaunchAgents/local.earshot.server.plist` |
| Logs | `~/Library/Logs/earshot/` |

- **Run it again at any time.** It downloads only what is missing, and continues a
  partial file.
- **It updates** an older install, also one from `deploy/install.sh`. The address,
  tokens and other settings stay. If the new version does not start, the old one
  comes back.
- **It never replaces a newer version**, but starts it if it is not running.
- `--plan` says what is still to download, and changes nothing.
- `--addr HOST:PORT` changes the address, which is `127.0.0.1:8090` at first.

Without FFmpeg, the server takes only WAV with 16-bit PCM samples. Other formats
get `415 unsupported_media`. A first install uses the FFmpeg of Homebrew if it is
there.

To remove Earshot:

```sh
"$HOME/Library/Application Support/Earshot/bin/earshot" setup --remove
```

The model and the tokens stay, unless you add `--model` and `--tokens`.

## For apps

Build the program with `scripts/build-release.sh`, which also writes its SHA-256.
Put it in your app, sign it with the app, and run `earshot setup --json`. Standard output then
has one JSON object per line. Ignore events, keys and codes that you don't know.

```json
{"event":"plan","steps":[{"id":"python","bytes":22754654},{"id":"packages","bytes":54303519},{"id":"model","bytes":1613977880},{"id":"start","bytes":0}]}
{"event":"progress","step":"model","done":784295941,"total":1613977880}
{"event":"done","url":"http://127.0.0.1:8090","version":"0.2.0"}
{"event":"error","code":"offline","message":"The download stopped: ..."}
```

- `plan` comes first. It lists the steps that are left, in order. `bytes` is what
  is still to download. `start` is always there. It took 18 seconds the first
  time on an M4 Pro.
- `progress` comes at most four times a second, and at the begin and end of a
  step. `total` can go up if a partial file cannot be used.
- The last line is `done` with exit status 0, or `error` with exit status 1. An
  error can also come without a plan. `done` means that the server has loaded its
  model and answers. `version` is newer than yours if a newer one was installed.
- `message` is plain English for the person.

| Code | Meaning |
|---|---|
| `offline` | The download server cannot be reached. Try again later. |
| `disk_full` | There is not enough free disk space. |
| `port_in_use` | Another program uses the address. |
| `unsupported` | Not Apple silicon, or macOS is too old. |
| `checksum` | A download is not the pinned file. It was not used. |
| `busy` | Another setup is running. |
| `cancelled` | Setup was stopped. |
| `newer_installed` | A newer version is installed, but does not start. |
| `failed` | Anything else; see the message and the logs. |

SIGTERM stops setup at any moment. Partial downloads stay for the next run. If it
was starting the new version, it first puts the old one back, so allow it a
minute. The same happens when it writes a line that nobody reads any more, for
example because your app crashed.

Then create a token for your app:

```sh
earshot token create "Name of the app" --output FILE
```
