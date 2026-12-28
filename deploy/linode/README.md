# Running on the Linode

The new service replaces the old OPK bot on the same server, in Docker, next to PocketBase and behind Apache. It costs nothing extra.

- The message queue and duplicate check stay in memory. That is fine for one server. Messages waiting in the queue survive a restart (`docker compose restart`, a deploy) but not a crash.
- The service shares the server's network: it still reaches PocketBase at `127.0.0.1:8090`, and school databases see the Linode's own IP address.
- It listens on `127.0.0.1:8086`, so only Apache can reach it, and it can run beside the old bot (8085) until you switch.

The AWS setup in `deploy/terraform` is for later, when traffic justifies it.

**Before you start:**

- Use Compose v2 (`docker compose`, with a space). The old `docker-compose` 1.x can't recreate containers on Docker 25 and later (it fails with `KeyError: 'ContainerConfig'`). If `docker compose version` fails, install the plugin as one file:

  ```sh
  sudo mkdir -p /usr/local/lib/docker/cli-plugins
  sudo curl -fsSL "https://github.com/docker/compose/releases/latest/download/docker-compose-linux-x86_64" \
    -o /usr/local/lib/docker/cli-plugins/docker-compose
  sudo chmod +x /usr/local/lib/docker/cli-plugins/docker-compose
  ```

- Build the image on your own computer and copy it over, so the server never compiles anything (that takes several hundred MB of memory):

  ```sh
  # on your computer, from the repository root
  docker buildx build --platform linux/amd64 -t opk-whatsapp-ai:local --load .
  docker save opk-whatsapp-ai:local | gzip > opk-whatsapp-ai-$(git rev-parse --short HEAD)-amd64.tar.gz
  scp opk-whatsapp-ai-*-amd64.tar.gz YOU@YOUR_SERVER:~

  # on the server
  gunzip -c ~/opk-whatsapp-ai-*-amd64.tar.gz | sudo docker load
  ```

  Then start with `--no-build` everywhere below instead of `--build`. Building on the server with `--build` also works if it has the memory and the `docker buildx` plugin.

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

   Any `PORT` or `LISTEN_HOST` in it is ignored: `docker-compose.yml` sets them.

   **Put any value that contains `$` in single quotes**, e.g. `PASSWORD='abc$123'`. Compose treats `$name` as a variable, even inside double quotes, and silently cuts it out. `sudo docker compose config > /dev/null` warns about each one; when it prints nothing, the file is fine.

   The file is readable only by its owner, so reading a value from it needs `sudo`, e.g. `sudo grep '^CHAT_API_KEY=' .env`.

3. **Build and start:**

   ```sh
   cd deploy/linode
   sudo docker compose up -d --no-build     # or --build to compile on the server
   sudo docker compose logs -f              # Ctrl-C to stop watching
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

   With `ORGS_FILE` set, the old single-business variables are no longer read on their own. The simplest way to keep OPK working is to point its entry at the names already in `.env`: `"chat_api_key_env": "CHAT_API_KEY"`, `"password_env": "POCKETBASE_PASSWORD"`, `"access_token_env": "WHATSAPP_ACCESS_TOKEN"`, and copy `POCKETBASE_EMAIL` and `WHATSAPP_PHONE_NUMBER_ID` into the file as plain values. The shared settings stay as they are: `OPENROUTER_*`, `WHATSAPP_APP_SECRET`, `WHATSAPP_VERIFY_TOKEN`.

   Every `*_env` field holds the **name** of a variable, never the secret itself: the file is world-readable. A school without its WhatsApp number yet can leave out its `whatsapp` section and be tested through `/api/chat` with its own chat key.

   Check the file before restarting: `python3 -m json.tool config/orgs.json > /dev/null && echo ok`.

4. **Restart:**

   ```sh
   sudo docker compose up -d --no-build --force-recreate
   sudo docker compose logs -f
   ```

   Each organization logs `connected`. If the school's database can't be reached, the school logs why and keeps retrying; OPK carries on regardless.

5. **Meta.** No webhook change: the school's number is in the same Meta app, so its messages arrive at the same URL and are routed by number.

## Updating

```sh
git pull                                  # brings docker-compose.yml up to date
# copy and load the new image as in "Before you start", built from the same commit
cd deploy/linode && sudo docker compose up -d --no-build --force-recreate
```

`git pull` alone doesn't change the running program; only a new image does.

Replies in progress finish before the old container stops (up to 25 seconds).

## Conversations

The assistant remembers each person's last 10 questions and answers, so follow-ups like "and her attendance?" work. A conversation ends after 30 minutes without a message, or when the person sends "reset" or "start over". Conversations are kept in memory only: a restart or deploy starts everyone afresh.

`/api/chat` remembers only when the caller sends its own `conversation_id` (letters, digits, `. _ : -`, up to 100 characters) with each message:

```sh
curl -s -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -d '{"message":"And last month?","conversation_id":"test-1"}' http://127.0.0.1:8086/api/chat
```

## Parent subscriptions

A school can charge parents for the assistant on WhatsApp. Staff are never charged. Add a `billing` section to the school's entry in `config/orgs.json` (see `orgs.example.json`):

- **Free trial:** `free_days` from the family's first message. A child enrolled later joins the family's trial and does not restart it.
- **Plans:** `plans` lists what parents can buy, in major units (`"amount": 10` is GHS 10).
- **One payment per family:** a payment covers every child of the parent who paid, so the other parent's phone is covered too.
- **Fair use:** `monthly_question_limit` caps each phone's questions per calendar month. Use 0 for no limit.
- **Paystack email:** Paystack needs an email for every payment, and parents don't give one. The service makes one from `receipt_email_domain`, like `p3f2a…@yourdomain.com`, without the phone number in it. Use a domain you own.

When access ends, a parent's next message gets a payment link for each plan. Links work with Mobile Money or card. When Paystack confirms a payment, the parent is thanked on WhatsApp and can carry on. If that notice is ever missed, the parent's next message checks with Paystack. New parents are welcomed with their free period. Parents are reminded, at most once a day, in the last 3 days of their free or paid period. Each payment sends the parent's phone number to Paystack, in the payment's metadata, so you can find it in Paystack's dashboard.

Setup:

1. **Paystack account.** Use a Ghana business account with Mobile Money enabled. Start with the **test** secret key (`sk_test_…`) and switch to the live key (`sk_live_…`) when it works.
2. **Secret.** Add the key to `.env`, under the name the file gives in `paystack_secret_key_env`:
   ```
   PAYSTACK_SECRET_KEY=sk_test_...
   ```
3. **Webhook.** In Paystack, under Settings → API Keys & Webhooks, set the webhook URL to `https://whatsapp-opk-ai.firstlovegallery.com/webhook/paystack`. Test and live have separate URLs; set both.
4. **Storage.** Subscriptions are kept in `deploy/linode/data/billing.db`, which survives restarts and deploys. Create the folder once, owned by the service's user:
   ```sh
   mkdir -p data && sudo chown 65532:65532 data
   ```
   Back this file up. It is the record of who has paid.
5. Restart with `sudo docker compose up -d --no-build --force-recreate`. The log shows `parents subscribe (30 free days)` and `Paystack webhook enabled`.

To test without waiting a month, set `"free_days": 0` while using the test key. Your next message as a parent then gets the payment links, and Paystack's test Mobile Money number completes the payment. Remember that a test number must be on a student's record to be treated as a parent.

## Monitoring dashboard

The service has a dashboard at `https://whatsapp-opk-ai.firstlovegallery.com/admin`. It shows:
- **Organizations:** each one's channels, and whether its data source is connected. When a source is down, it shows the last error.
- **Problems first:** a banner lists any data source that is down and any messages that failed in the last hour.
- **Activity:** answered, refused and failed messages over 1 hour, 24 hours, 7 days or 30 days. It also shows reply times, the number of people, and AI model calls, tokens and cost.
- **Most common errors:** errors grouped together, each with a hint on how to fix it. Below that, the latest failures: who it was (masked number and role), and the error.
- **Data source history:** when each source went down and came back.
- **Subscriptions,** when parents pay: payments, revenue, students covered.
- **Service details:** version, uptime, model, queue and memory.

No message text is stored, and phone numbers are masked.

To turn it on:

1. **Password.** Pick a long random password, at least 16 characters:
   ```sh
   openssl rand -hex 24
   ```
   Add it to `.env`:
   ```
   ADMIN_TOKEN=<the password>
   ```
   The browser asks for a user name and password. Any user name works.
2. **Storage.** The history is kept for 90 days in `deploy/linode/data/monitor.db`. It uses the same folder as subscriptions, so create that folder once if you haven't:
   ```sh
   mkdir -p data && sudo chown 65532:65532 data
   ```
   Without it the dashboard still works, but its history is lost on every restart, and it says so.
3. Restart. The log shows `Dashboard enabled at /admin`.

Build the image with its version so the dashboard shows which commit is running:
```sh
docker buildx build --platform linux/amd64 --build-arg VERSION=$(git rev-parse --short HEAD) -t opk-whatsapp-ai:local --load .
```

The dashboard can't tell you when the whole server is down. For that, use a free uptime monitor, such as UptimeRobot or Better Stack. Point it at `/health` (the server is answering) and `/health/datasource` (every data source is connected; answers 503 if not), and it will email you when either fails.

## Checking on it

- Logs: `docker compose logs -f --since 1h`
- Status: `docker compose ps`, and `curl -s http://127.0.0.1:8086/health/datasource` for each organization's data source.
