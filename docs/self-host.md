# Run a board for your team

The board (the *hub*) is one program and one folder. It never runs anyone's code: each person's computer does that and
connects to it. A small server is enough.

## With the program

```sh
gatehouse serve --url https://gatehouse.example.com --signup invite --trust-proxy
```

It answers on `127.0.0.1:4717`. Put a web server that does https in front of it. With Caddy that is the whole setup:

```
gatehouse.example.com {
	reverse_proxy 127.0.0.1:4717
}
```

## With a container

Put the `Dockerfile` from the release next to the unpacked Linux program, then:

```sh
docker build -t gatehouse .
docker run -d --name gatehouse --restart unless-stopped -p 127.0.0.1:4717:4717 -v gatehouse:/data gatehouse \
  serve --listen 0.0.0.0 --url https://gatehouse.example.com --signup invite --trust-proxy
```

## First steps

1. Make the first account. With `--signup invite`, `gatehouse serve` prints a link when it starts (in a container:
   `docker logs gatehouse`). Only that link can claim the board, once; after that people need an invitation. Without
   `--signup invite`, anyone who can reach the address can sign up, each in an organisation of their own that nobody
   else sees.
2. Invite people. Gatehouse gives you a link to send; it sends no mail itself.
3. On each computer with code on it, press **Add a machine** on the board and run the line it shows, inside a project:
   `gatehouse join https://gatehouse.example.com CODE`
   One computer can join several teams, on this board or another. Each team's jobs and projects are kept in a folder of
   their own and are never sent to the other. After a restart, `gatehouse join` alone carries on with all of them.
   Checks and agents on that computer get a basic environment only. If a check needs more, such as a test database's address, name it:
   `gatehouse join --org TEAM --pass-env DATABASE_URL` (`--org` only with several teams). It is remembered; `gatehouse
   doctor` lists the names. Best is a user account of its own for this, with nothing private in it ([why](security.md)).
4. Turn on passkeys for approvals if a merge must never depend on a password alone ([why](security.md)).

`--trust-proxy` is only for a server behind your own web server. Leave it out if people reach Gatehouse directly.

## Someone forgot their password

On the server, while the board runs: `gatehouse reset-password ann@example.com` (in a container:
`docker exec gatehouse /gatehouse reset-password ann@example.com`). It prints a link that works once, for one hour. Send
it to that person yourself. Using it signs out all their browsers; it does not remove their passkeys.

## Backups

```sh
gatehouse backup                                                  # makes gatehouse-backup-DATE.tar.gz
docker exec gatehouse /gatehouse backup - > gatehouse-backup.tar.gz   # the same, from the container
```

This is safe while the board runs. The file holds the key that signs approvals and everyone's password hashes, so keep
it as safe as the server.

To put it back, on an empty folder: `gatehouse restore FILE`, then start. In a container:

```sh
docker run --rm -i -v gatehouse:/data -v "$PWD":/in:ro gatehouse restore /in/gatehouse-backup.tar.gz
```

Everyone signs in again. Each connected computer keeps its own history and sends whatever the board is missing.

Then check two things. People and machines you removed after the backup was made are back: look through both lists and
remove them again. And a job started after the backup now counts as started by whoever connected that machine.

Everything lives in `$GATEHOUSE_HOME`: in the container `/data`, otherwise `~/.local/state/gatehouse`.

## Updating

Replace the program (or build the container again) and restart. Computers reconnect by themselves. Take a backup first.

## Limits

One organisation may store 5 GB; change it with `--max-gb N`. When it is full, new jobs stop; everything else works.

## Payments

Off, and not needed for your own team. They turn on only when all three of `GATEHOUSE_STRIPE_KEY`,
`GATEHOUSE_STRIPE_WEBHOOK_SECRET` and `GATEHOUSE_STRIPE_PRICE` are set. In Stripe, send
`checkout.session.completed` and `customer.subscription.*` to `/api/billing/webhook`.
