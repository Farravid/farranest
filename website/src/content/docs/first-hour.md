---
title: Your first hour
description: From an empty server to a watched app with an alert, a backup and an update, step by step.
---

This guide installs Farranest on one server and uses it on a small sample app: you get an alert when the app stops, back it up, update it and, if you have a local model, connect it. Do the steps in order. Each one uses what the previous one left.

The commands are for Debian 13, signed in as a user that can use `sudo` and Docker. At the end there is a section to [remove the sample app](#remove-the-sample-app).

## Before you start

You need:

- a Linux server with Docker, the `compose` plugin and `git`, on your private network. Farranest must not be reachable from the internet;
- the packages `restic` and `polkitd` on that server: `sudo apt install restic polkitd`. Restic has to be 0.17 or newer to create a repository. Debian 12, Ubuntu 22.04 and Ubuntu 24.04 have an older one; [Backups](../backups/#create-a-repository) says how to replace it;
- the [ntfy](https://ntfy.sh/) app on your phone, for the alert. Subscribe to a topic with a long name that nobody can guess, because anyone who knows the name can read it.

Ports 8080 (Farranest) and 8085 (the sample app) must be free.

## 1. Install Farranest

```sh
cd ~
git clone -b main https://github.com/Farravid/farranest.git
cd farranest
openssl rand -base64 32 > secrets/farranest_secret_key.txt
chmod 600 secrets/farranest_secret_key.txt
sudo chown 65532:65532 secrets/farranest_secret_key.txt
docker compose up -d
```

Farranest only listens on the server itself. If you sit at another computer, open a tunnel from it and leave it open:

```sh
ssh -L 8080:127.0.0.1:8080 you@server.home.arpa
```

Open `http://localhost:8080`. The wizard asks for four things:

1. The admin account. The password needs at least 10 characters. Press *Create account*.
2. Docker. Press *Test connection*, then *Continue*.
3. Alerts. Press *Skip for now*. You set them up in step 4.
4. AI. Press *Not now*.

Press *Go to Overview*.

[Install](../install/) explains each command and how to update Farranest later.

## 2. Add the server as a machine

The agent measures the machine it runs on. With `--tasks` it can also run backups. From the `farranest` folder:

```sh
cd ~/farranest
sudo sh deploy/agent/install.sh --local --tasks
```

Within a minute, *Infrastructure → Machines* shows the server with its CPU, memory and disks.

To add another machine, press *Add machine* there and run the command it gives you on that machine. [Add machines](../add-machines/) covers this, and Windows.

## 3. Approve an app

Start the sample app, a web server with one page:

```sh
sudo mkdir -p /opt/appdata/hello/html
echo '<h1>Hello</h1>' | sudo tee /opt/appdata/hello/html/index.html
sudo tee /opt/appdata/hello/compose.yaml <<'EOF'
services:
  hello:
    image: nginx:1.28.0-alpine
    restart: unless-stopped
    ports:
      - "8085:80"
    volumes:
      - ./html:/usr/share/nginx/html:ro
EOF
cd /opt/appdata/hello
docker compose up -d
```

The version is an old one on purpose, so that step 6 has something to update.

Farranest looks for new containers every two minutes. When it finds this one, *Overview › Waiting for you* shows **Add “Hello” to Overview with its monitor**. Press *Approve*. The app now has a card on Overview, and Farranest checks that it answers.

Approve **Check for updates?** in the same list. It lets Farranest ask Docker Hub and the other registries which versions of your images exist. Until you approve it, Farranest does not contact them.

## 4. Get your first alert

1. Open *Settings → Alerts* and turn on *Send alerts via ntfy*.
2. Write the *ntfy server* (`https://ntfy.sh`, or your own) and the *Topic* you subscribed to.
3. Press *Save*, then *Send test*. Your phone gets a message titled "Farranest test".

Now stop the app:

```sh
cd /opt/appdata/hello
docker compose stop
```

Farranest checks more than once before it says that something is down, so the alert takes a minute or two: **Down: hello-hello-1**. The incident is also under *Overview*. Start the app again:

```sh
docker compose start
```

You get **Recovered: hello-hello-1**, with how long it was down. [Notifications](../notifications/) covers the other channels, quiet hours and what each severity does.

## 5. Make your first backup

Backups use restic. First create the file with the repository's password:

```sh
sudo sh -c 'umask 077; set -C; mkdir -p /root/.restic; head -c 32 /dev/urandom | base64 > /root/.restic/pass; cat /root/.restic/pass'
```

The command prints the password. Save it in your password manager: without it nobody can read the backups.

Create the repository:

1. Open *Automation → Backups* and press *Add repository*, then *Create a new one*.
2. *Name*: `house`. *Repository*: `/srv/backups/house`. *Password file*: `/root/.restic/pass`.
3. Tick the box that says you have saved the password, and press *Create repository*.

Create the backup and run it:

1. In *Automation → Backups*, press *New backup*.
2. *Name*: `hello`. *What it does*: `Saves the sample app`. *What to back up*: `/opt/appdata/hello`. Leave the rest: it runs every day at 03:00 and deletes old copies by the rule on the page.
3. Press *Create backup* and confirm.
4. Go back to *Automation → Backups*, open **Saves the sample app**, press *Run now* and confirm.

In about a minute the backup shows *Fine*. Open the repository and press *Read again*: it has one snapshot, and *Explore* shows the files in it.

:::caution
This repository is on the same disk as the app, which is enough to learn but does not protect you if the disk fails. For your own data use another disk, another machine or a remote service. See [Backups](../backups/).
:::

## 6. Update the app

To update an app, the agent has to use Docker and write in the app's folder. You allow that on the server, one folder at a time. Access to Docker is equivalent to root.

```sh
sudo usermod -aG docker farranest-agent
sudo mkdir -p /etc/systemd/system/farranest-agent.service.d
sudo tee /etc/systemd/system/farranest-agent.service.d/override.conf <<'EOF'
[Service]
SupplementaryGroups=docker
ReadWritePaths=/opt/appdata
CapabilityBoundingSet=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE
AmbientCapabilities=CAP_CHOWN CAP_FOWNER CAP_DAC_OVERRIDE
EOF
sudo tee -a /etc/farranest/agent.yml <<'EOF'
compose:
  roots: [/opt/appdata]
EOF
sudo systemctl daemon-reload
sudo systemctl restart farranest-agent
```

Run this once. A second run would leave two `compose` sections in `agent.yml`, and the agent would not start.

1. Open *Containers & Updates* and press *Check now*. The list shows `hello` with the version it runs and the newer one.
2. Press *Update*. The dialog says what is going to happen: Farranest changes the image line of `compose.yaml`, keeps a copy of the file, starts the new version and watches it. If the app fails, it puts the old file back.
3. Press *Update* to confirm.

When it finishes, `http://server.home.arpa:8085` still shows your page, and `compose.yaml` has the new version:

```sh
grep image /opt/appdata/hello/compose.yaml
```

[Configuration](../configuration/#where-an-update-is-applied) explains how Farranest decides where to apply an update, including apps that you keep in Git.

## 7. Connect a local model (optional)

Farranest works without AI. If you have a server that speaks the OpenAI chat API, such as Ollama, llama.cpp or vLLM:

1. Open *Settings → AI* and turn on *Enable AI*.
2. Press *Add connection*. Choose *OpenAI-compatible* as the provider.
3. Write the *Base address*, which usually ends in `/v1`, and the *Model*, with the name the server gives it. Leave the key empty if the server does not ask for one.
4. Press *Add connection* to save it, then *Test* next to its name. It answers with the time the model took.

For Ollama on another machine the address is like `http://192.0.2.20:11434/v1`. For a model on this same server, use `http://host.docker.internal:11434/v1`. `127.0.0.1` does not work, because Farranest runs in a container, where that address is the container itself. For the same reason the model has to listen beyond `127.0.0.1`: with Ollama, set `OLLAMA_HOST=0.0.0.0`. Everyone on your network can then use it, unless your firewall says otherwise.

While AI is on, Farranest uses the model by itself too, for example to suggest names and groups. [AI](../ai/) says what it sends to the model, and which models work.

## Next

- Put Farranest behind [your reverse proxy](../reverse-proxy/) with HTTPS, and write its address in *Settings → Alerts → Farranest address*. Links in alerts and the command to add machines use it.
- [Add your other machines](../add-machines/).
- [Set up who can sign in](../sign-in/).
- [Back up Farranest itself](../farranest-backup/).
- If a step failed, see [Common problems](../troubleshooting/).

## Remove the sample app

First delete the backup `hello` and the repository `house` in *Automation → Backups*. Deleting a repository in Farranest leaves its files on the disk. Then, on the server:

```sh
cd /opt/appdata/hello
docker compose down
cd ~
sudo rm -r /opt/appdata/hello /srv/backups/house
```

Keep the `/opt/appdata` folder while the agent's configuration names it: without it the agent does not start.
