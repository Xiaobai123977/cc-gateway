package topology

import "encoding/json"

func QuerySchema() QueryResult {
	return QueryResult{Mode: "schema", Schema: json.RawMessage(querySchema)}
}

const querySchema = `{
  "format":"All four use DisallowUnknownFields. ? optional. Untyped = string.",
  "worker submit":"No arguments.",
  "layout": {
    "directory": {
      "root": ".cc-topology/topology.json",
      "shards": ".cc-topology/leaves/<module>.json",
      "dependencies": ".cc-topology/dependencies.json",
      "probes": ".cc-topology/probe.json"
    }
  },
  "topology.json":"nodes:node[],edges?:edge[],verify?:verify,auxiliary_paths?:glob[]",
  "leaves/*.json":"parent:skeleton ID,nodes:node[],edges?:edge[]",
  "dependencies.json":"dependencies:dependency[]",
  "probe.json":"nodes:{ID:probe}",
  "node":"id,name,kind?,summary?,description?,constraints?:string[],meta?:object(entry?:bool),verify?:verify,code_anchors?:anchor[],children?:node[]",
  "edge":{"fields":"from,to:ID|external,id?,label?,response?,description?,meta?:object","layer":"string?=default","direction":["oneway","roundtrip"]},
  "anchor":"path:relative glob,symbols?:string[],note?",
  "verify":"steps:step[] (max 24),inherit_root?:bool=true",
  "step":"name,command xor argv:string[],workdir_rel?:repo-relative,timeout_sec?:1..3600=60,required?:bool=true",
  "dependency":{"fields":"id,name,kind,version?,note?,phase?,probeability?,platforms?:string[],optional?:bool,manifest?:path,consumers?:ID[]","kind":["runtime","native_lib","library","cli","service","env"],"phase":["runtime","build","dev","both"],"probeability":["local","platform_only","external_required","mock_only"]},
  "probe":{"status":["probed","unprobeable"],"note":"nonblank"},
  "coverage":{
    "quadrant":["all","dead_unowned","dead_owned","unowned_active","healthy"],
    "debt":["unowned_file","unreachable_file","overlapping_owner","missing_anchor_file","missing_anchor_symbol","missing_dep_manifest"],
    "gate":"Ownership, overlapping claims, missing anchor files or manifests, and confirmed Go symbol misses can block submit/merge. Unreachable files and non-Go symbol misses are advisory ledger findings.",
    "dead_owned":"Owned, unreachable. Roots: Go main, *.sh/*.ps1/*.html, __main__.py/main.py/manage.py/main.rs/lib.rs/build.rs, auxiliary_paths, meta.entry=true, external edges (outbound or roundtrip).",
    "exclude":"Tests (including *_test.go), .cc-topology/**, dirs .git/vendor/node_modules/test/tests/__tests__/testdata/examples/fixtures. Anchors still checked."
  },
  "example": {
    "topology.json":{"nodes":[{"id":"app","name":"App","children":[{"id":"cli","name":"CLI"}]}],"verify":{"steps":[{"name":"Test","argv":["go","test"]}]},"auxiliary_paths":["go.mod"]},
    "leaves/cli.json":{"parent":"cli","nodes":[{"id":"main","name":"Main","code_anchors":[{"path":"main.go"}]}],"edges":[{"from":"external","to":"main"}]},
    "dependencies.json":{"dependencies":[{"id":"go","kind":"cli","name":"Go","consumers":["main"]}]},
    "probe.json":{"nodes":{"main":{"status":"probed","note":"Ran CLI"}}}
  }
}`
