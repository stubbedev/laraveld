package state

import (
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel/laraveltest"
	"github.com/stubbedev/laraveld/internal/resp/resptest"
	"github.com/stubbedev/laraveld/internal/workspace/workspacetest"
)

const testClusterNodes = 3

// redisClusterConfig is config/database.php with the redis cluster
// connection named connection on cluster's nodes.
func redisClusterConfig(t *testing.T, cluster *resptest.Cluster, connection string) string {
	t.Helper()

	nodes := make([]string, 0, testClusterNodes)

	for _, seed := range cluster.Seeds() {
		host, port, err := net.SplitHostPort(seed)
		if err != nil {
			t.Fatal(err)
		}

		nodes = append(nodes, fmt.Sprintf(`['host' => '%s', 'port' => '%s']`, host, port))
	}

	return `<?php return ['redis' => ['client' => 'phpredis', 'clusters' => ['` + connection + `' => [` +
		strings.Join(nodes, ", ") + `]]]];`
}

// keysOnTwoNodes are two keys with prefix whose slots lie on different nodes.
func keysOnTwoNodes(cluster *resptest.Cluster, prefix string) []string {
	first := prefix + testDefaultQueue

	for index := 0; ; index++ {
		other := fmt.Sprintf("%sq%d", prefix, index)
		if cluster.Owner(other) != cluster.Owner(first) {
			return []string{first, other}
		}
	}
}

func TestStateCacheReadsARedisCluster(t *testing.T) {
	t.Parallel()

	const prefix = "c_"

	cluster := resptest.StartCluster(t, testClusterNodes)
	keys := keysOnTwoNodes(cluster, prefix)

	for _, key := range keys {
		cluster.Set(key, key)
	}

	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("cache"): `<?php return ['default' => 'redis', 'prefix' => '` + prefix + `', 'stores' => [
    'redis' => ['driver' => 'redis', 'connection' => 'cache'],
]];`,
		testConfigFile("database"): redisClusterConfig(t, cluster, "cache"),
	})

	for _, key := range keys {
		out := runStateCache(t, proj, cacheArgs("", strings.TrimPrefix(key, prefix)))
		if !out.Found || out.Key != key || out.Value != key {
			t.Errorf("found %t, key %q, value %q; want %q", out.Found, out.Key, out.Value, key)
		}
	}

	var overview struct {
		DBSize    int      `json:"dbsize"`
		Keys      []string `json:"keys"`
		Addresses []string `json:"addresses"`
	}

	answer, err := stateCache(t.Context(), proj, cacheArgs("", ""))
	if err != nil {
		t.Fatal(err)
	}

	decodeState(t, answer, &overview)

	if overview.DBSize != len(keys) || !slices.Equal(slices.Sorted(slices.Values(overview.Keys)), keys) ||
		len(overview.Addresses) != testClusterNodes {
		t.Errorf("overview = %+v, want %d keys %v on %d primaries", overview, len(keys), keys, testClusterNodes)
	}
}

func TestStateQueueSamplesARedisCluster(t *testing.T) {
	t.Parallel()

	cluster := resptest.StartCluster(t, testClusterNodes)
	lists := keysOnTwoNodes(cluster, "queues:")
	queues := make([]string, len(lists))

	for i, list := range lists {
		queues[i] = strings.TrimPrefix(list, "queues:")
		cluster.RPush(list, `{"job":"`+queues[i]+`"}`)
	}

	proj := laraveltest.Project(t, laraveltest.Files{
		testConfigFile("queue"): `<?php return ['connections' => [
    'redis' => ['driver' => 'redis', 'connection' => 'default'],
]];`,
		testConfigFile("database"): redisClusterConfig(t, cluster, "default"),
	})

	var out struct {
		Sample []map[string]any `json:"sample"`
		Error  string           `json:"sample_error"`
	}

	reader := queueReader{proj: proj, now: workspacetest.Now()}

	answer, err := stateQueue(t.Context(), reader, queueArgs("redis", strings.Join(queues, ",")))
	if err != nil {
		t.Fatal(err)
	}

	decodeState(t, answer, &out)

	if len(out.Sample) != len(queues) {
		t.Errorf("sample = %+v (%s), want one job of each of %v", out.Sample, out.Error, queues)
	}
}
