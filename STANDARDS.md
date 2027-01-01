# Dockworks platform standards

Every project runs on Dockworks and is set up the same way. The agent team (devops-agent) maintains these standards.

## 1. Standard services

| Need | Standard | Dockworks service | Notes |
|---|---|---|---|
| Relational database | **MySQL 8** | `dockworks_mysql_8` | One database + user per app instance |
| Object/file storage (S3) | **RustFS** | `dockworks_rustfs_1-0-7` | S3 API, path-style; one bucket per app instance. Chosen over MinIO: the MinIO community edition is unmaintained since 2026 and its official images are being withdrawn; RustFS 1.0 (Apache-2.0) reached GA in September 2026. |
| Cache / key-value | **Redis 6** | `dockworks_redis_6` | Key prefix per app instance |
| Message broker | **RabbitMQ 3** | `dockworks_rabbitmq_3` | One vhost + user per app instance |
| Mail (development) | **Mailpit** | `dockworks_mailpit_1-21` | SMTP 1025 |
| Reverse proxy / TLS | **Traefik** | `dockworks_traefik_3-8` | `*.dev.ivoplas.com`: public DNS → 127.0.0.1 (dnsmasq as offline fallback), publicly trusted Let's Encrypt wildcard certificates (DNS-01) |

Projects **use** these shared services and do not run their own copies. MinIO has been removed from Dockworks.

## 2. Project-specific services

Services that only one project needs live in that project's repository, in the same structure as `services/` here:

```
.dockworks/{service}/{version}/
├── config/
├── Dockerfile
└── …
```

## 3. Story instances (Projectstandaard v1)

Projects live at `~/Projects/IvoPlas/{Project}/` with a bare repo in `.repo/` and one git worktree per GitHub issue in `project/{nr}/`. Each worktree runs its own instance:

| Resource | Name |
|---|---|
| Compose project | `{project}-{nr}` |
| URL | `https://{nr}.{project}.dev.ivoplas.com` |
| MySQL | database/user `{project}_{nr}` |
| RabbitMQ | vhost/user `{project}-{nr}` |
| S3 bucket | `{project}-{nr}` |
| Redis | prefix `{project}:{nr}:` |

Managed by `story-workspace` (agent team). Instances of closed issues are removed hourly, except worktrees with uncommitted or unpushed work.

## 4. Changing a standard: platform decision

A project may not deviate from a standard on its own. If another technology is better:

1. The devops-agent (with the dev-agent) writes an ADR in `docs/adr/`. It covers the problem, the alternatives, a comparison (features, maintenance and community, license, security, performance, operational load), the migration effort per existing app, a migration plan and a rollback path.
2. The owner decides.
3. On approval: an epic "Platform migration: <x>" with one story per app. **All apps migrate**, so the platform stays uniform.
