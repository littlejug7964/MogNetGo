# MogNetGo

Backend for Final Fantasy III (DS) Mognet: login, checking and downloading
letters, and sending letters to friends. It speaks SSLv3 to the DS itself,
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

Point `wf001.wifi.square-enix.com` at this host. The game finds the server
through the NAS service-location request for `svc=0000`, so the NAS reply must
name this host as `svchost`; the port comes from the game (54927).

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

## Certificate

Final Fantasy III trusts only Square Enix's own root, so the certificate is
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
| 0xD3 login `{0, 1004, gs_profile_id, token}` | 0xD4 `{value}` |
| 0xD2 check mail `{1}` | 0xC9 `{waiting}` |
| 0xD1 next `{1}`, then 0xCC get `{1}` (up to 5 per session) | 0xC9 `{0}`, then 0xCF `{more=0, len, letter}` |
| 0xCD upload `{1, len, letter}` | 0xC9 `{len}` (must equal len) |
| 0xD5 resolve `{n, gs_profile_ids[n]}` | 0xD6 `{n, values[n]}` (identity; 0 is a DS error) |
| 0xD0 address `{1, value}` | 0xC9 `{0}`; the upload goes to that player |

Letters are 0x100 bytes with the sender's GameSpy profile id at +0; the
receiving DS drops letters from players not on its friend list.
`internal/letter` decodes the known fields.

## Known gaps

- **Login tokens aren't checked.** The server trusts the profile id the DS
  sends, so anyone could read another player's mail. `mognet.TokenChecker` is
  the hook for validating the NAS token; it needs the WFC server's data.
- Recipients aren't checked against the sender's friend list (the DS filters
  on receipt).
- Screen text for the 0xCA error codes is unknown, so bans can't yet show a
  meaningful message.

## Tests

`go test -race ./...`. The `internal/yssd` and `internal/mognet` tests replay
two real DS sessions and require byte-identical replies, in plaintext and
over SSLv3.
