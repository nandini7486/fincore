# Deploying FinCore for free

One small server runs everything, as Docker Compose does locally, with
Caddy in front for HTTPS ([ADR 0019](decisions/0019-free-deployment.md)).
The target is Oracle Cloud's **Always Free** Arm VM: no monthly charge,
enough memory for the whole stack. Any Ubuntu 24.04 server with 4 GB+ RAM
and ports 80/443 open works the same way.

> **Free tier terms change.** As of mid-2026 Oracle's Always Free Ampere
> allowance is **2 OCPUs and 12 GB RAM** in total (halved from 4/24 in
> June 2026), 200 GB of block storage and 10 TB of outbound traffic a
> month. Check [Oracle's Always Free page](https://docs.oracle.com/en-us/iaas/Content/FreeTier/resourceref.htm)
> before you start: if your VM is larger than the allowance when the trial
> ends, Oracle stops and then deletes it. Signing up needs a card for
> identity checks; Always Free resources are not charged. Idle VMs (low
> CPU, network and memory use over 7 days) may be reclaimed.

## 1. Create the server (you, in the browser)

1. Sign up at [cloud.oracle.com](https://cloud.oracle.com/) with your own
   email. Pick a home region near you (it cannot be changed later; Arm
   capacity varies by region).
2. **Compute → Instances → Create instance**
   - Image: **Canonical Ubuntu 24.04** (the Arm/aarch64 build).
   - Shape: **Ampere → VM.Standard.A1.Flex**, **2 OCPUs, 12 GB** (the whole
     free allowance; not more).
   - Networking: a public subnet, **assign a public IPv4 address**.
   - SSH keys: upload your public key (`~/.ssh/id_ed25519.pub`).
   - Boot volume: the default 50 GB is enough.
   If it says "out of capacity", try another availability domain or later.
3. **Open ports 80 and 443:** Instance → Subnet → Security List → Add
   Ingress Rules: source `0.0.0.0/0`, TCP, destination ports `80` and then
   `443`. (SSH, 22, is already open.) `setup.sh` opens them in the server's
   own firewall too.
4. Note the public IP, e.g. `140.238.10.20`.

## 2. A name for HTTPS

Let's Encrypt needs a domain name, not an IP. Two free options:

- **No domain:** use `140-238-10-20.sslip.io` (your IP with dashes).
  sslip.io answers any such name with that IP. Nothing to set up.
- **Your own domain:** an `A` record pointing at the IP.

## 3. Install (on the server)

```sh
ssh ubuntu@140.238.10.20
sudo apt-get update && sudo apt-get install -y git
git clone https://github.com/nandini7486/fincore.git && cd fincore
sudo devops/deploy/setup.sh 140-238-10-20.sslip.io
```

`setup.sh`:

- installs Docker;
- opens 80/443 in the server's firewall;
- writes `devops/deploy/.env.prod` with fresh random passwords and a JWT
  key. This happens once, the file is mode 600, and nothing is printed;
- builds the images (on the server, for Arm);
- starts the stack;
- installs a nightly database backup.

The first start takes about 10 minutes (image builds).

Then create your admin user, as it prints, and open
`https://140-238-10-20.sslip.io`.

## 4. Day to day

| Task | Command (on the server, in `fincore/`) |
|---|---|
| Update to the latest code | `git pull && sudo devops/deploy/setup.sh` |
| Status | `sudo docker compose -p fincore ps` |
| Logs | `sudo docker compose -p fincore logs -f api worker` |
| Grafana, Mailpit (private) | from your laptop: `ssh -L 3000:127.0.0.1:3000 -L 8025:127.0.0.1:8025 ubuntu@IP`, then http://localhost:3000 and http://localhost:8025 |
| Backup now | `sudo FINCORE_ROOT=$PWD /usr/local/sbin/fincore-backup` |
| Restore | into an empty database: `gunzip -c FILE \| sudo docker compose -p fincore exec -T postgres psql -U fincore -d fincore` |
| Reconcile the books | `sudo docker compose -f devops/docker-compose.yml -f devops/deploy/docker-compose.prod.yml --env-file devops/deploy/.env.prod -p fincore run --rm fincorectl reconcile` |

Backups stay on the same disk: copy them off the server (`scp`) if the
data matters.

## What is public

Only Caddy, on 80 (a redirect) and 443. It serves the dashboard and
`/api`. Everything else is on the server's loopback interface or Docker's
private network:

- Postgres;
- NATS;
- the AI service;
- Mailpit;
- Grafana;
- Prometheus.

Emails go to Mailpit, not to real inboxes (ADR 0017). Reading them needs
SSH.

## Tested before deploying

`devops/scripts/deploy-check.sh` runs this exact configuration on a
laptop, with Caddy's local CA standing in for Let's Encrypt. It checks:

- secrets are required;
- only Caddy is exposed;
- HTTPS and the http → https redirect work;
- real client IPs reach the audit log;
- payments, live scoring and email work;
- backup and restore work;
- every image exists for arm64.

What it cannot test is Oracle itself (sign-up, capacity, the security
list) and Let's Encrypt issuing for your name. Those are the steps above.
