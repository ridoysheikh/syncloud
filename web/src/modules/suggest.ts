/* What the dashboard offers in place of typing. */
import { useDatabases } from "@/lib/databases";
import { useProjects, useServiceIndex } from "@/lib/workloads";
import { useDomains } from "@/modules/domains/lib";
import { useIamUsers } from "@/modules/iam/IamPages";
import { useAddressOptions } from "@/modules/network/addresses";

export const ENV_NAMES = ["production", "staging", "preview", "qa", "dev"];
export const HTTP_METHODS = ["GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"];
export const CORS_HEADERS = ["Authorization", "Content-Type", "Accept", "Origin", "X-Requested-With", "X-Api-Key"];
export const CLIENT_IP_HEADERS = ["CF-Connecting-IP", "X-Forwarded-For", "X-Real-IP", "True-Client-IP", "Fly-Client-IP"];

const unique = (v: string[]) => [...new Set(v.filter(Boolean))].sort();

/** Registered domains and the host names services answer on. */
export function useHostnames(): string[] {
  const { data: domains = [] } = useDomains();
  const { data: services = [] } = useServiceIndex();
  const hosts = services.flatMap((s) => s.endpoints.map((e) => e.replace(/^https?:\/\//, "").replace(/[:/].*$/, "")));
  return unique([...domains.map((d) => d.name), ...hosts]);
}

/** The names services resolve by inside the private network. */
export function useInternalNames(): string[] {
  const { data: services = [] } = useServiceIndex();
  return unique(services.flatMap((s) => [s.dnsName, `tasks.${s.dnsName}`]));
}

/** Public addresses of this server. */
export function useServerAddresses(): string[] {
  const { options } = useAddressOptions({ exclude: ["you", "ssh", "policy", "attempt", "blocked"] });
  return options.map((o) => o.value);
}

/** IAM resource names of projects, environments, services and databases. */
export function useResourceNames(): string[] {
  const { data: projects = [] } = useProjects();
  const { data: services = [] } = useServiceIndex();
  const { data: databases = [] } = useDatabases();
  const project = (p: string) => `srn:syncloud:project/${p}`;
  return [
    "srn:syncloud:*",
    ...projects.flatMap((p) => [project(p.name), `${project(p.name)}/*`, ...p.environments.map((e) => `${project(p.name)}/env/${e}`)]),
    ...services.map((s) => `${project(s.project)}/env/${s.environment}/service/${s.name}`),
    ...databases.map((d) => `srn:syncloud:database/${d.name}`),
  ];
}

export function useUserEmails(): string[] {
  const { data: users = [] } = useIamUsers();
  return unique(users.filter((u) => u.kind === "user").map((u) => u.email));
}

export const BRANCHES = ["main", "master", "develop", "release/*"];
export const CONTEXT_DIRS = [".", "app", "server", "web", "api"];
export const DOCKERFILES = ["Dockerfile", "Dockerfile.prod", "docker/Dockerfile"];
export const IMAGE_TAGS = ["latest", "stable", "production", "staging"];
export const PATH_PREFIXES = ["/api", "/app", "/admin", "/v1", "/auth"];
export const HEALTH_PATHS = ["/healthz", "/health", "/ready", "/ping", "/"];
export const HEALTH_COMMANDS = ["pg_isready -q", "redis-cli ping", "curl -fsS http://localhost:8080/healthz", "wget -qO- http://localhost:8080/healthz", "test -f /tmp/healthy"];
export const TEST_COMMANDS = ["npm test", "npm run lint", "pnpm test", "go test ./...", "pytest", "cargo test", "bundle exec rspec"];
export const RUN_COMMANDS = ["npm run migrate", "npx prisma migrate deploy", "python manage.py migrate", "bundle exec rails db:migrate", "php artisan migrate --force", "npm run worker", "node worker.js"];
export const BUILD_VARS = ["NODE_ENV", "NPM_TOKEN", "GITHUB_TOKEN", "PIP_INDEX_URL", "GOFLAGS"];
export const ENV_KEYS = ["NODE_ENV", "PORT", "LOG_LEVEL", "DATABASE_URL", "REDIS_URL", "SECRET_KEY", "API_KEY", "PUBLIC_URL", "TZ"];
export const S3_REGIONS = ["auto", "us-east-1", "us-east-2", "us-west-2", "eu-central-1", "eu-west-1", "eu-west-2", "ap-south-1", "ap-southeast-1", "ap-northeast-1"];
export const REGION_LABELS = ["eu-central", "eu-west", "us-east", "us-west", "ap-south", "ap-southeast"];
export const ZONE_LABELS = ["hetzner-fsn", "hetzner-nbg", "contabo-nbg", "ovh-gra", "do-fra"];
