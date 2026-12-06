package topology

import "encoding/json"

func QuerySchema() QueryResult {
	return QueryResult{Mode: "schema", Schema: json.RawMessage(querySchema)}
}

const querySchema = `{
  "layout": {
    "directory": {
      "root": ".cc-topology/topology.json",
      "shards": ".cc-topology/leaves/<module>.json",
      "dependencies": ".cc-topology/dependencies.json",
      "probes": ".cc-topology/probe.json"
    }
  },
  "edge": {"layer":["data","control"],"direction":["oneway","roundtrip"]},
  "dependency": {"kind":["runtime","native_lib","library","cli","service","env"]},
  "probe": {"status":["probed","unprobeable"]},
  "anchor": {"path":"repository-relative","symbols":"optional source declarations, with current lines in query results"},
  "example": {
    "topology.json": {"nodes":[{"id":"app","name":"App","summary":"Application entry point"}],"edges":[]},
    "leaves/app.json": {"parent":"app","nodes":[{"id":"app-main","name":"main.go","kind":"file","code_anchors":[{"path":"main.go"}]}]},
    "dependencies.json": {"dependencies":[]},
    "probe.json": {"nodes":{"app-main":{"status":"probed","note":"Ran the entry point"}}}
  }
}`
