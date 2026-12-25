package topology

import "encoding/json"

func QuerySchema() QueryResult {
	return QueryResult{Mode: "schema", Schema: json.RawMessage(querySchema)}
}

const querySchema = `{
  "format":"All four JSON documents use DisallowUnknownFields. ? optional. Untyped = string.",
  "mcp_tools":["topology","worker","wait","merge"],
  "worker submit":"No arguments. Checks only the current diff and .cc-topology/probe.json ledger.",
  "layout": {
    "directory": {
      "root": ".cc-topology/topology.json",
      "shards": ".cc-topology/leaves/<module>.json",
      "dependencies": ".cc-topology/dependencies.json",
      "probes": ".cc-topology/probe.json"
    }
  },
  "topology.json":"nodes:node[],edges?:edge[],auxiliary_paths?:glob[]",
  "leaves/*.json":"parent:skeleton ID,nodes:node[],edges?:edge[]",
  "dependencies.json":"dependencies:dependency[]",
  "probe.json":"nodes?:{ID:probe},checks?:check[],passes?:{target_or_path:pass}",
  "node":"id,name,kind?,summary?,description?,constraints?:string[],meta?:object,code_anchors?:anchor[],children?:node[]",
  "edge":{"fields":"from,to:ID|external,id?,label?,response?,description?,meta?:object","layer":"string?=default","direction":["oneway","roundtrip"]},
  "anchor":"path:relative glob (multiple modules may share a file),symbols?:string[],note?",
  "dependency":{"fields":"id,name,kind,version?,note?,phase?,probeability?,platforms?:string[],optional?:bool,manifest?:path,consumers?:ID[]","kind":["runtime","native_lib","library","cli","service","env"],"phase":["runtime","build","dev","both"],"probeability":["local","platform_only","external_required","mock_only"]},
  "probe":{"status":["probed","unprobeable"],"note":"nonblank"},
  "check":{"name":"nonblank","status":["passed","failed","untested"],"note?":"concise command/result summary"},
  "pass":{"kind?":"unowned_file|missing_anchor_file|missing_dep_manifest","note":"nonblank responsibility rationale"},
  "coverage":{
    "findings":["unowned_file","missing_anchor_file","missing_dep_manifest"],
    "gate":"Language-agnostic diff check. For any finding, either fix it or record a nonblank pass entry in .cc-topology/probe.json under passes[target] or passes[path].",
    "exclude":"Tests (including *_test.go), .cc-topology/**, dirs .git/vendor/node_modules/test/tests/__tests__/testdata/examples/fixtures."
  },
  "example": {
    "topology.json":{"nodes":[{"id":"app","name":"App","children":[{"id":"cli","name":"CLI"}]}],"auxiliary_paths":["go.mod"]},
    "leaves/cli.json":{"parent":"cli","nodes":[{"id":"main","name":"Main","code_anchors":[{"path":"main.go"}]}],"edges":[{"from":"external","to":"main"}]},
    "dependencies.json":{"dependencies":[{"id":"go","kind":"cli","name":"Go","consumers":["main"]}]},
    "probe.json":{"nodes":{"main":{"status":"probed","note":"Ran CLI"}},"checks":[{"name":"unit tests","status":"passed","note":"go test ./..."}],"passes":{"legacy.txt":{"kind":"unowned_file","note":"Temporary migration file owned by release team"}}}
  }
}`
