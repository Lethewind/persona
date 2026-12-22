package node

// Universal node testkit entry point. The former monolithic helper file is split by responsibility into
// testkit_shard_<domain>_test.go. Put a shared helper in the file for its real consuming domain, or in a
// //persona:layer testkit subpackage for a secondary domain; do not grow this entry into another dumping ground.
// Every testkit_shard_* file is untagged, so every node compile shard includes it, and it must stay free of
// Test/Benchmark/Fuzz/Example functions.
