# Earshot

![A green studio microphone between an audio waveform and lines of transcript](docs/images/earshot-banner.png)

A local speech-to-text server for Apple Silicon. Earshot uses Whisper to
transcribe audio clips, such as voice messages, for other apps on a private network.

## Install

`earshot setup` installs Earshot with everything it needs, and starts it. Other
apps can run it for their users. See [Set up Earshot](docs/setup.md).

## Run locally

On Apple Silicon, install Go, Python 3.12, and FFmpeg with the
[`fd` protocol](https://ffmpeg.org/ffmpeg-protocols.html#fd) available. On macOS 27,
`go run` does not work with Go 1.22; 1.23.12 and newer work.

```sh
python3.12 -m venv .venv
.venv/bin/python -m pip install mlx-whisper==0.4.3
export EARSHOT_PYTHON="$PWD/.venv/bin/python"
go run ./cmd/earshot fetch-model
go run ./cmd/earshot serve --insecure-no-auth
```

Open `http://127.0.0.1:8090/ui/` to choose an audio clip or record with your
microphone, then select **Transcribe**. Choose **Korean** to transcribe Korean
speech in Hangul. Or select **Start listening** and talk: each turn appears when
you finish. To add that to your own app, see [Hands-free turns](docs/hands-free.md).
The last command runs the local demo without a token on the
default loopback address. Add `--fake-engine` to try the UI with a fixed
transcript.
For authenticated use, set `EARSHOT_TOKENS_FILE` and omit
`--insecure-no-auth`. `earshot token create "what it is for"` makes a token, and
`earshot token list` and `earshot token revoke` manage them; see
[Tokens](docs/deploy.md#tokens). See the [HTTP contract](CONTRACT.md) for token file
format and request examples.

Whisper knows about 100 languages. [Languages](docs/languages.md) has test results
for 14 of them.

The server verifies the pinned model files at startup and downloads missing
assets. Set `EARSHOT_MODEL_DIR` to override the default cache path
`~/.cache/earshot/models`.

On macOS, Earshot announces itself on the local network with mDNS (Bonjour) when
it listens on all addresses, such as `:8090`, so that clients can find it. It
announces nothing on a loopback address or any other single address. Behind a
proxy, set `EARSHOT_ADVERTISE` or pass `--advertise` with the base URL clients
should use, such as `https://name.example/earshot`. Everyone on the local
network can read that name. Set it to `off` to announce nothing. See
[Discovery](CONTRACT.md#discovery).

To list the servers that announce themselves, run `scripts/discover.py` on a Mac
on the same network. Add `--json` for JSON.

Set `EARSHOT_QUEUE` or pass `--queue` to change the default of four waiting
requests. A queue limit of zero allows one active request and no waiting.
Earshot writes JSON request logs to stderr with status, error code, and
elapsed time. On SIGINT or SIGTERM it closes its listener and gives admitted
requests up to 30 seconds to finish before canceling them.

## Test

```sh
go test ./...
node --test 'internal/earshot/uitest/*.test.mjs'
EARSHOT_INTEGRATION=1 go test -count=1 ./internal/mlx
```

To check live listening in a real browser, start a server and run
`node scripts/check-ui.mjs <chromium> http://127.0.0.1:8090 testdata/en.wav`,
with `EARSHOT_TOKEN` set if it needs one. It
uses a clip as the microphone and causes no permission prompts.

The integration suite uses the configured Python interpreter, cached model,
and FFmpeg with Opus encoding support. It requires access to Metal.
See the [macOS deployment guide](docs/deploy.md) for LaunchAgent and proxy setup,
and [PLAN.md](PLAN.md) for remaining work.

For an existing deployment, see the Git-ignored `LOCAL.md` in the provisioning
checkout for instance addresses and how to retrieve its bearer token.

## License

[MIT](LICENSE)
