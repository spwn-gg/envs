package scaffold

import (
	"sort"
	"strings"
)

// knownPort is a well-known container port (PRD 011 FR-5): its spwn port name and protocol.
type knownPort struct {
	name     string
	protocol string // "http" or "tcp"
	what     string // for the comment, e.g. "Postgres"
}

// wellKnownPorts maps container ports every developer recognises to stable spwn port names. Ports not here are
// named after the service and default to http, which gives them a preview URL.
var wellKnownPorts = map[int]knownPort{
	5432:  {"pg", "tcp", "Postgres"},
	6379:  {"redis", "tcp", "Redis"},
	3306:  {"mysql", "tcp", "MySQL"},
	27017: {"mongo", "tcp", "MongoDB"},
	9200:  {"search", "http", "Elasticsearch/OpenSearch"},
	5672:  {"amqp", "tcp", "AMQP"},
	15672: {"rabbitmq", "http", "RabbitMQ management"},
	4566:  {"aws", "http", "LocalStack"},
	11211: {"memcached", "tcp", "memcached"},
	9092:  {"kafka", "tcp", "Kafka"},
	1025:  {"smtp", "tcp", "SMTP"},
}

// knownImage describes an infrastructure image spwn init recognises (PRD 011 FR-6).
type knownImage struct {
	kind string
	// aliases are the image repository's last path element, without registry, namespace or tag.
	aliases []string
	// dataDir is the directory the image keeps its state in; a Compose volume mounted there becomes a [data.*] entry.
	dataDir string
	// ready runs inside the container and exits 0 once the service answers.
	ready string
	// cache marks services whose data a fork should not copy (fork = "empty").
	cache bool
	// ports names ports specific to this image, consulted before wellKnownPorts.
	ports map[int]knownPort
}

var knownImages = []knownImage{
	{kind: "postgres", aliases: []string{"postgres", "postgresql", "postgis", "timescaledb", "timescaledb-ha", "pgvector"},
		dataDir: "/var/lib/postgresql/data", ready: "pg_isready -h 127.0.0.1"},
	{kind: "redis", aliases: []string{"redis", "redis-stack", "redis-stack-server"},
		dataDir: "/data", ready: "redis-cli ping", cache: true},
	{kind: "valkey", aliases: []string{"valkey"},
		dataDir: "/data", ready: "valkey-cli ping", cache: true},
	{kind: "mysql", aliases: []string{"mysql", "percona"},
		dataDir: "/var/lib/mysql", ready: "mysqladmin ping -h 127.0.0.1 --silent"},
	{kind: "mariadb", aliases: []string{"mariadb"},
		dataDir: "/var/lib/mysql", ready: "healthcheck.sh --connect --innodb_initialized"},
	{kind: "mongo", aliases: []string{"mongo", "mongodb"},
		dataDir: "/data/db", ready: "mongosh --quiet --eval 'db.runCommand({ ping: 1 }).ok'"},
	{kind: "elasticsearch", aliases: []string{"elasticsearch"},
		dataDir: "/usr/share/elasticsearch/data", ready: "curl -sf http://127.0.0.1:9200/_cluster/health"},
	{kind: "opensearch", aliases: []string{"opensearch"},
		dataDir: "/usr/share/opensearch/data", ready: "curl -sf http://127.0.0.1:9200/_cluster/health"},
	{kind: "rabbitmq", aliases: []string{"rabbitmq"},
		dataDir: "/var/lib/rabbitmq", ready: "rabbitmq-diagnostics -q ping"},
	{kind: "minio", aliases: []string{"minio"},
		dataDir: "/data", ready: "mc ready local",
		ports: map[int]knownPort{9000: {"s3", "http", "MinIO S3 API"}, 9001: {"minio-console", "http", "MinIO console"}}},
	{kind: "localstack", aliases: []string{"localstack", "localstack-pro"},
		dataDir: "/var/lib/localstack", ready: "curl -sf http://127.0.0.1:4566/_localstack/health"},
}

// recogniseImage returns the known image for an image reference such as "postgres:16", "docker.io/library/redis"
// or "ghcr.io/acme/pgvector@sha256:…", or nil.
func recogniseImage(ref string) *knownImage {
	repo := imageRepository(ref)
	if repo == "" {
		return nil
	}
	last := repo[strings.LastIndex(repo, "/")+1:]
	for i := range knownImages {
		for _, a := range knownImages[i].aliases {
			if last == a {
				return &knownImages[i]
			}
		}
	}
	return nil
}

// imageRepository strips the tag and digest from an image reference.
func imageRepository(ref string) string {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	// A colon after the last slash is a tag; before it, a registry port.
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		ref = ref[:colon]
	}
	return ref
}

// matchesDataDir reports whether a volume target holds the image's data directory: the same path, a parent of it
// (the Postgres 18 image mounts /var/lib/postgresql) or a directory under it.
func matchesDataDir(target, dataDir string) bool {
	target = strings.TrimSuffix(target, "/")
	return target == dataDir || strings.HasPrefix(dataDir, target+"/") || strings.HasPrefix(target, dataDir+"/")
}

// secretLike reports whether an environment variable name suggests a credential the draft must not copy.
func secretLike(name string) bool {
	u := strings.ToUpper(name)
	return strings.HasSuffix(u, "_KEY") || strings.HasSuffix(u, "_TOKEN") || strings.HasSuffix(u, "_SECRET") ||
		strings.Contains(u, "PASSWORD") || strings.Contains(u, "PASSWD")
}

func sortedStrings(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}
