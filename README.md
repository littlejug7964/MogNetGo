# MogNetGo

Backend for the Square Enix DS mail service used by Final Fantasy III
(Mognet) and Final Fantasy Crystal Chronicles: Ring of Fates (MogMail): login,
checking and downloading letters, and sending letters to friends. It speaks SSLv3 to the DS itself,
using [v3courier](https://github.com/littlejug7964/v3courier)'s `sslv3`
package, and keeps letters in SQLite.

```
DS ──SSLv3──► mognetgo :54927 ──► SQLite
```

## Running

```sh
go build ./cmd/mognetgo

# the certificate comes from v3courier (see "Certificate" below)
mognetgo -cert technet-001.der -key mognet_key.pem -db mognet.db
```

Point `wf001.wifi.square-enix.com` at this host. Both games use it, in every
region, so one server answers them all. The game finds the server through the
NAS service-location request for `svc=0000`, so the NAS reply must name this
host as `svchost`; the port comes from the game (54927).

| Game | Gamecodes | GameSpy game name / key | Title ids (US, EU, JP) |
|---|---|---|---|
| Final Fantasy III | AFFE, AFFP, AFFJ | `ffantasy3usds` / `6Ta8ww`, `ffantasy3euds` / `9zRsJF`, `ffantasy3ds` / `6cidXe` | 1004, 1007, 1001 |
| Ring of Fates | AFXE, AFXP, AFXJ | `ffcryschronds` / `z9WMZJ` (all regions) | 1015, 1016, 1006 |

The game names and keys are for the WFC server. Logins with any other title
id are refused.

To work on v3courier at the same time, put both checkouts side by side and
run `go work init ./v3courier ./MogNetGo` in their parent folder; keep the
`go.work` file out of both repositories.

| Flag | Default | |
|---|---|---|
| `-tls-listen` | `:54927` | SSLv3 addresses for DSes (empty: none) |
| `-cert`, `-key` | | certificate chain (PEM or DER, comma-separated) and RSA key |
| `-listen` | | plaintext addresses, for running behind an external SSL front end |
| `-proxy-protocol` | off | expect a PROXY v1 header on `-listen` connections |
| `-db` | `mognet.db` | SQLite file (WAL mode) |
| `-retention` | `720h` | delete delivered letters after this long (`0` keeps them) |
| `-max-pending` | `0` | cap the check-mail count |
| `-login-value` | `1` | u32 in the login reply (meaning unknown) |
| `-ack-unknown` | off | answer unknown request types with a generic OK |
| `-handshake-timeout`, `-idle-timeout`, `-shutdown-grace`, `-log-level`, `-log-format` | | |

## Deploying with Docker

On a server with Docker Engine and the Compose plugin:

```sh
git clone https://github.com/littlejug7964/mognetgo.git && cd mognetgo
mkdir secrets
cp /path/to/genuine_leaf.der secrets/   # Square Enix's technet-001 certificate

# Build the certificate and key with v3courier (no Go install needed)
docker run --rm -v "$PWD/secrets:/s" -w /s golang:1.26-alpine \
  go run github.com/littlejug7964/v3courier/cmd/v3courier@v0.1.0 \
  cert build -genuine genuine_leaf.der -key mognet_key.pem -generate-key -out technet-001.der
sudo chown 65532:65532 secrets/mognet_key.pem   # the container's user

docker compose up -d --build
docker compose logs -f
```

Open TCP port 54927 in the server's firewall. The container runs as a
non-root user with a read-only filesystem and no capabilities; the key and
certificate are mounted as Compose secrets, and `secrets/` is ignored by git
and by the Docker build.

Letters live in the `mognet_data` volume. To back it up:

```sh
docker compose stop
docker run --rm -v mognet_data:/data -v "$PWD:/backup" alpine \
  tar czf /backup/mognet-data.tgz -C /data .
docker compose start
```

To update: `git pull && docker compose up -d --build`.

### Running behind TechnetRouter

Every Square Enix DS title connects to `wf001.wifi.square-enix.com:54927`
with the same certificate, so one address can serve them all only through
[TechnetRouter](https://github.com/littlejug7964/technetrouter). It ends the
SSL session, reads the title id in the login and passes the session to the
right server. Behind it, this server publishes nothing and doesn't need the
certificate or key. It listens in plaintext on port 9000 of the shared
`technet` Docker network, where the router reaches it as `mognetgo:9000`,
and gets each DS's address from the router's PROXY header.

Start the router first: its stack creates the `technet` network. Then:

```sh
cp .env.example .env              # then uncomment COMPOSE_FILE in .env
docker compose up -d --build
docker network inspect technet    # this server's container should be listed
```

`.env` adds `compose.router.yaml` to the stack. Without `.env` the server
runs standalone as above (open port 54927). `docker compose -f compose.yaml -f
compose.router.yaml up -d` does the same for one command. Compose 2.24.4 or
newer is needed. On Windows, write `;` between the files instead of `:`.
Switching from standalone keeps the data volume.

To run a second set beside the first, such as a test router and its
servers, give each set its own network with `TECHNET_NETWORK` (the same
name in the router's `.env` and each server's) and its own
`COMPOSE_PROJECT_NAME`, so containers and volumes stay apart too. Both are
in `.env.example`.

Never publish port 9000: anyone who could reach it could claim any source
address in a PROXY header.

## Certificate

Both games trust only Square Enix's own root, so the certificate is
Square Enix's genuine `technet-001` certificate with your key appended (the DS
checks the signed part but uses the last key it finds):

```sh
v3courier cert build -genuine genuine_leaf.der -key mognet_key.pem -generate-key -out technet-001.der
v3courier cert verify -cert technet-001.der -ca sqex_root_ca.pem -name technet-001 -clear-expired -key mognet_key.pem
```

A failed handshake is logged with a hint; "encrypted to a different key" means
the DS rejected the certificate or the key doesn't match it.

## Protocol

Little-endian: `u32 length | "YSSD" | u32 type | body`.

| DS request | Server reply |
|---|---|
| 0xD3 login `{0, title_id, gs_profile_id, token}` | 0xD4 `{value}` |
| 0xD2 check mail `{box}` | 0xC9 `{waiting}` |
| 0xD1 next `{box}`, then 0xCC get `{box}` (up to 5 per session) | 0xC9 `{0}`, then 0xCF `{more, len, data}` chunks |
| 0xCD upload `{box, len, first ≤0x400 bytes}`, then 0xCF `{more, len, data}` chunks | 0xC9 `{len}` once complete (must equal len) |
| 0xD5 resolve `{n, gs_profile_ids[n]}` | 0xD6 `{n, values[n]}` (identity; 0 is a DS error) |
| 0xD0 address `{box, value}` | 0xC9 `{0}`; the upload goes to that player |

Mail is kept per game, mailbox and recipient. FF3 only uses box 1: letters are
0x100 bytes with the sender's GameSpy profile id at +0, and the receiving DS
drops letters from players not on its friend list. `internal/letter` decodes
the known fields. Ring of Fates uses box 1 (0x20-byte items, sent to each
friend) and boxes 2 and 3 (0x77c-byte items); their layouts aren't decoded.

## Known gaps

- **Login tokens aren't checked.** The server trusts the profile id the DS
  sends, so anyone could read another player's mail. `mognet.TokenChecker` is
  the hook for validating the NAS token; it needs the WFC server's data.
- Recipients aren't checked against the sender's friend list (the DS filters
  on receipt).
- Screen text for the 0xCA error codes is unknown, so bans can't yet show a
  meaningful message.
- Ring of Fates support follows the game's code but hasn't been tested
  against a DS yet. What boxes 1 and 3 carry, and whether box 3 items are
  addressed with 0xD0, needs captures.

## Tests

`go test -race ./...`. The `internal/yssd` and `internal/mognet` tests replay
two real FF3 sessions and require byte-identical replies, in plaintext and
over SSLv3.
