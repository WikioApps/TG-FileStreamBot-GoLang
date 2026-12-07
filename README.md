<h1 align="center">Telegram File Stream Bot</h1>
<p align="center">
  </a>
  <p align="center">
    <a herf="https://github.com/EverythingSuckz/TG-FileStreamBot">
        <img src="https://filestream.bot/logo.svg" height="100" width="100" alt="File Stream Bot Logo">
    </a>
</p>
  <p align="center">
    A Telegram bot to <b>generate direct link</b> for your Telegram files.
    <br />
    << <a href="https://filestream.bot/getting-started">Visit docs</a> |  <a href="https://filestream.bot/support">Support</a> >>
  </p>
</p>




## Single-admin streaming on Deplexo

Set `ALLOWED_USERS` to your numeric Telegram user ID, give the main bot permission to post in `LOG_CHANNEL`, and add the three helper bots to that same private channel with access to its messages. Set `HOST` to the public HTTPS origin. The complete environment is in [fsb.sample.env](fsb.sample.env).

Send or forward a Telegram file to the main bot in a private chat. Telegram forwards the existing media to the log channel on its servers. Anyone with the generated link can play, seek or download the file. The Stream and Download buttons use the same HTTP byte-range handler.

For one viewer, the main token and `MULTI_TOKEN1` through `MULTI_TOKEN3` stripe a single transfer across four accounts. Large files use 1 MiB RPCs. When a link is generated, the bot can read the opening block in the background and prepare the helpers for the file's data center. Subsequent GETs fetch fresh locations per bot. The process retains up to two extra 1 MiB blocks for repeated header and tail probes, shared across every file and request.

Use `STREAM_CONCURRENCY=4`, `STREAM_BUFFER_COUNT=8`, `STREAM_TIMEOUT_SEC=15`, `STREAM_MAX_RETRIES=3`, `GOMEMLIMIT=90MiB` and `GOGC=50`. The release workflow tests a 4 GiB HTTP transfer using simulated Telegram clients inside a read-only 128 MiB container and publishes both Linux binaries. Once the release completes, Deplexo can build the image from the Dockerfile.

The Go media-session and prefetch behavior was adapted from [weebzone/Telegram-Stremio's downloader](https://github.com/weebzone/Telegram-Stremio/blob/43ec937ce791da9c2045d9b48e3a7f01e64a2af0/Backend/helper/custom_dl.py) and [its stream route](https://github.com/weebzone/Telegram-Stremio/blob/43ec937ce791da9c2045d9b48e3a7f01e64a2af0/Backend/fastapi/routes/stream_routes.py).

## Credits

- [@celestix](https://github.com/celestix) for [gotgproto](https://github.com/celestix/gotgproto)
- [@divyam234](https://github.com/divyam234/teldrive) for his [Teldrive](https://github.com/divyam234/teldrive) Project
- [@krau](https://github.com/krau) for adding image support

## Copyright

Copyright (C) 2026 [EverythingSuckz](https://github.com/EverythingSuckz) under [GNU Affero General Public License](https://www.gnu.org/licenses/agpl-3.0.en.html).

TG-FileStreamBot is Free Software: You can use, study share and improve it at your
will. Specifically you can redistribute and/or modify it under the terms of the
[GNU Affero General Public License](https://www.gnu.org/licenses/agpl-3.0.en.html) as
published by the Free Software Foundation, either version 3 of the License, or
(at your option) any later version. Also keep in mind that all the forks of this repository MUST BE OPEN-SOURCE and MUST BE UNDER THE SAME LICENSE.
