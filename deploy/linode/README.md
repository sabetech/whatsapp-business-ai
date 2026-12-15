# Running on the Linode

The new service replaces the old OPK bot on the same server, in Docker, next to PocketBase and behind Apache. It costs nothing extra.

- The message queue and duplicate check stay in memory. That is fine for one server. Messages waiting in the queue survive a restart (`docker compose restart`, a deploy) but not a crash.
- The service shares the server's network: it still reaches PocketBase at `127.0.0.1:8090`, and school databases see the Linode's own IP address.
- It listens on `127.0.0.1:8086`, so only Apache can reach it, and it can run beside the old bot (8085) until you switch.

The AWS setup in `deploy/terraform` is for later, when traffic justifies it.

## Phase 1: replace the old bot, OPK only

The new code still reads the old single-business settings, so OPK's existing `.env` works unchanged and nothing changes in Meta.

1. **Get the code** on the server (the `multi-org` branch), e.g.:

   ```sh
   git fetch && git checkout multi-org && git pull
   ```

2. **Settings.** Copy the old bot's `.env` into `deploy/linode/` and make it readable only by you:

   ```sh
   cp /path/to/old-bot/.env deploy/linode/.env
   chmod 600 deploy/linode/.env
   ```

   Any `PORT` or `LISTEN_HOST` in it is ignored: `docker-compose.yml` sets them. Values in quotes are fine.

3. **Build and start:**

   ```sh
   cd deploy/linode
   docker compose up -d --build
   docker compose logs -f        # Ctrl-C to stop watching
   ```

   The log should say `Organization "default": connected to pocketbase data source`.

4. **Check it** from the server itself:

   ```sh
   curl -s http://127.0.0.1:8086/health
   curl -s http://127.0.0.1:8086/health/datasource
   curl -s -H "Authorization: Bearer $CHAT_API_KEY" -H 'Content-Type: application/json' \
     -d '{"message":"How many sales today?"}' http://127.0.0.1:8086/api/chat
   ```

   (Set `CHAT_API_KEY` in your shell to the key from `.env` first, or paste it in.)

5. **Switch Apache.** In the HTTPS virtual host for `whatsapp-opk-ai.firstlovegallery.com`, replace the old `ProxyPass` / `ProxyPassReverse` lines with those in `apache-proxy.conf` (port 8086). Then:

   ```sh
   sudo apachectl configtest && sudo systemctl reload apache2
   ```

   WhatsApp messages now reach the new service. Send the OPK number a message to confirm.

6. **Stop the old bot** (however it is run now: systemd, pm2, screen...) so it doesn't start again on reboot. The new one restarts on its own (`restart: unless-stopped`).

**To go back:** point Apache at 8085 again, reload it, start the old bot, and `docker compose down`.

## Phase 2: add the school

1. **From the school:** a read-only MySQL login, the database host, their real staff role names, and their WhatsApp number added to the same Meta app. Give them the Linode's public IP so they allow it through their database firewall:

   ```sh
   curl -s -4 https://ifconfig.me
   ```

2. **Organizations file.** Copy `orgs.example.json` to `deploy/linode/config/orgs.json` and fill it in. It holds no secrets, only the names of the variables that do. The service runs as an unprivileged user, so the file must be world-readable:

   ```sh
   chmod 644 deploy/linode/config/orgs.json
   ```

   For OPK, keep `"url": "http://127.0.0.1:8090"`.

3. **Secrets.** Add to `deploy/linode/.env` every `*_env` name the file uses, plus:

   ```sh
   ORGS_FILE=/config/orgs.json
   ```

   With `ORGS_FILE` set, the old single-business variables (`CHAT_API_KEY`, `POCKETBASE_*`, `WHATSAPP_PHONE_NUMBER_ID`, ...) are ignored, so move OPK's values into the names its entry uses (e.g. `OPK_CHAT_API_KEY`). The shared ones stay: `OPENROUTER_*`, `WHATSAPP_APP_SECRET`, `WHATSAPP_VERIFY_TOKEN`.

4. **Restart:**

   ```sh
   docker compose up -d
   docker compose logs -f
   ```

   Each organization logs `connected`. If the school's database can't be reached, the school logs why and keeps retrying; OPK carries on regardless.

5. **Meta.** No webhook change: the school's number is in the same Meta app, so its messages arrive at the same URL and are routed by number.

## Updating

```sh
git pull
cd deploy/linode && docker compose up -d --build
```

Replies in progress finish before the old container stops (up to 25 seconds).

## Checking on it

- Logs: `docker compose logs -f --since 1h`
- Status: `docker compose ps`, and `curl -s http://127.0.0.1:8086/health/datasource` for each organization's data source.
