# Telegram File Stream

Send a file to the bot in a private chat. It replies with a file card. Tap **Play** for video or audio, **Preview** for images or PDFs, or **Download** to save a file. Separate copy buttons give you the link for your player and the direct link for your download manager. Only the Telegram users listed in `ALLOWED_USERS` can create links. Anyone with a link can open it.

## In Telegram

| Command | What it does |
| --- | --- |
| `/start` | Open the home screen. |
| `/link` | Reply to one of your files to get its link, or open the submission instructions. |
| `/recent` | Reopen your last eight file links from this process session. |
| `/help` | See the playback instructions, sharing rules and command list. |
| `/status` | See uptime, online bot accounts, download workers and the prefetch window. |
| `/bots` | See which accounts are online, connecting, retrying, or need credentials. |
| `/ping` | Measure a round trip from the service to Telegram. |
| `/about` | Check the running version and access rules. |

Every slash command gets a new reply in your private chat, including repeated commands and commands selected from Telegram’s command menu. Buttons navigate within the reply you tap. A file card’s **Menu** and **Recent files** buttons open a separate reply so its playback and download links stay within reach. Restarting clears the recent list. Original file cards and URLs continue to work while the log-channel message and public host remain available.

## Configure

1. Create the main bot and any helper bots with BotFather. Add them to a private storage channel. The main bot needs to post, and every helper needs to read the stored messages.
2. Set `API_ID`, `API_HASH`, `BOT_TOKEN`, `LOG_CHANNEL` and `ALLOWED_USERS`. For a single admin, enter your numeric Telegram user ID in `ALLOWED_USERS`. Add `MULTI_TOKEN1`, `MULTI_TOKEN2` and `MULTI_TOKEN3` for four-account streaming.
3. Set `HOST` to your public HTTPS origin. Render, Koyeb and Railway can supply their assigned public domains automatically. Managed web services should supply `PORT`. The local default is `8080`.

The full template includes the settings for a 128 MiB deployment. Keep the existing `HASH_LENGTH` when upgrading. [Environment template](fsb.sample.env)

## Deploy

Run one always-on web service per main token. It needs outbound HTTPS to the Telegram Bot API, MTProto connectivity to Telegram data centers, inbound HTTP for the download links and writable temporary storage. The private menu uses long polling. When moving an existing webhook bot, remove its webhook and stop the previous poller before starting this service. A host that sleeps also pauses Telegram interactions.

| Host | Working configuration |
| --- | --- |
| Deplexo | Deploy `main` using the root `Dockerfile`. GitHub Actions compiles both Linux binaries and the Dockerfile downloads the matching release. A Dockerfile-only build context works. |
| Heroku | Use one web dyno with the Go buildpack, set `HOST` to the actual app URL and leave `PORT` to Heroku. The Procfile starts `bin/fsb run`. [Deploy to Heroku](https://heroku.com/deploy?template=https://github.com/WikioApps/TG-FileStreamBot-GoLang) |
| Koyeb | Create a web service from Git, select `Dockerfile.source`, expose HTTP port 8080 at `/`, and enter your environment variables. [Deploy to Koyeb](https://app.koyeb.com/deploy?type=git&repository=github.com%2FWikioApps%2FTG-FileStreamBot-GoLang&branch=main&builder=dockerfile&dockerfile=Dockerfile.source&ports=8080%3Bhttp%3B%2F) |
| Render | Apply the Blueprint to run the prebuilt release, enter the required secrets, then add any helper tokens to the service environment. Select an always-on plan for continuous Telegram operation. [Deploy to Render](https://render.com/deploy?repo=https://github.com/WikioApps/TG-FileStreamBot-GoLang) |
| Linux VPS | Use Docker Compose below, or download the `amd64` or `arm64` binary, verify it against `fsb-checksums.txt`, make it executable and run `./fsb-linux-<arch> run`. For remote players, set `HOST` to your public domain and route it to the service. [Linux releases](https://github.com/WikioApps/TG-FileStreamBot-GoLang/releases/tag/latest) |
| Other Docker or Go hosts | Build this checkout with `Dockerfile.source`, or use the native build and start commands below. Image-only services can run the built image from your registry. |

For a VPS with Compose, copy the environment template, fill in the credentials and start the service from the checkout.

```sh
cp -n fsb.sample.env fsb.env
# Fill in fsb.env before starting.
docker compose --env-file fsb.env up -d --build
```

For a native Go host, build and run from the repository root. The executable loads `fsb.env` when present and accepts process environment variables.

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o fsb ./cmd/fsb
./fsb run
```

The HTTP listener binds to the assigned port during startup. Use `/healthz` for liveness and `/readyz` once the main account connects and Telegram accepts the first update poll. Helpers connect in the background, with up to two logins at once. Each login allows 90 seconds for a data-center move and three minutes overall. After a transient failure, the helper retries automatically and joins new streams when online. Open `/bots` and tap **Refresh** to check all four accounts. Keep the host's proxy configured for long-lived streaming responses and HTTP byte ranges.

## Streaming

Playback and direct downloads share an ordered, bounded worker pool. Each bot obtains its own fresh file reference and reads 1 MiB blocks for large files. The process can warm the opening block and retains up to two 1 MiB blocks for repeated player probes. The stream resumes from a new bot on retry and refreshes expired references.

The defaults are four concurrent data RPCs, eight in-flight or reordered blocks, a 15-second block timeout, three retries, `GOMEMLIMIT=90MiB` and `GOGC=50`. Set Go runtime overrides in the process environment before launch. The release workflow tests four MTProto logins against local Telegram data centers, including two slow migrations, and an ordered 4 GiB download with simulated accounts. Each check runs in a read-only 128 MiB container.

## Credits and license

This fork builds on [EverythingSuckz/TG-FileStreamBot](https://github.com/EverythingSuckz/TG-FileStreamBot). It uses [gotgproto](https://github.com/celestix/gotgproto) by celestix and draws on [Teldrive](https://github.com/divyam234/teldrive) by divyam234. Krau contributed image support. The media-session and prefetch design draws on [weebzone/Telegram-Stremio](https://github.com/weebzone/Telegram-Stremio/blob/43ec937ce791da9c2045d9b48e3a7f01e64a2af0/Backend/helper/custom_dl.py).

Copyright © 2026 EverythingSuckz. Distributed under the GNU Affero General Public License, version 3 or later. [License](LICENSE)
