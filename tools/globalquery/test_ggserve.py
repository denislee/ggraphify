#!/usr/bin/env python3
"""Tests for ggserve: loading, path rewriting, and the HTTP routes."""
from __future__ import annotations

import json
import os
import shutil
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from pathlib import Path

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import ggserve  # noqa: E402


def _graph_json():
    return {
        "directed": False,
        "multigraph": False,
        "graph": {},
        "nodes": [
            {
                "id": "alpha:a",
                "label": "AlphaService",
                "repo": "alpha",
                "source_file": "internal/a.go",
                "source_location": "L10",
                "community": "1",
            },
            {
                "id": "alpha:b",
                "label": "alphaHelper",
                "repo": "alpha",
                "source_file": "internal/b.go",
                "source_location": "L20",
                "community": "1",
            },
            {
                "id": "zeta:z",
                "label": "ZetaClient",
                "repo": "zeta",
                "source_file": "z.go",
                "source_location": "L1",
                "community": "2",
            },
        ],
        "links": [
            {"source": "alpha:a", "target": "alpha:b", "relation": "calls"},
            {"source": "alpha:a", "target": "zeta:z", "relation": "imports"},
        ],
    }


class GgserveTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="ggserve-test-")
        self.root = Path(self.tmp)

        self.graph_path = self.root / "global-graph.json"
        self.graph_path.write_text(json.dumps(_graph_json()), encoding="utf-8")

        # manifest + .graphify_root for alpha only (zeta deliberately absent).
        # The root file lives beside the manifest's source_path (the per-repo graph).
        alpha_root = self.root / "src" / "alpha"
        alpha_root.mkdir(parents=True, exist_ok=True)

        alpha_graph = self.root / "k" / "alpha" / "graph.json"
        alpha_graph.parent.mkdir(parents=True, exist_ok=True)
        alpha_graph.write_text("{}", encoding="utf-8")
        (alpha_graph.parent / ".graphify_root").write_text(
            str(alpha_root), encoding="utf-8"
        )

        self.manifest_path = self.root / "global-manifest.json"
        self.manifest_path.write_text(
            json.dumps({"repos": {"alpha": {"source_path": str(alpha_graph)}}}),
            encoding="utf-8",
        )

        self.expected_alpha = str(alpha_root)
        home = os.path.expanduser("~")
        if self.expected_alpha == home or self.expected_alpha.startswith(home + os.sep):
            self.expected_alpha = "~" + self.expected_alpha[len(home):]

        self.state = None
        self.httpd = None
        self.thread = None
        self.base = None

    def tearDown(self):
        if self.httpd is not None:
            self.httpd.shutdown()
            self.httpd.server_close()
        if self.thread is not None:
            self.thread.join(timeout=5)
        shutil.rmtree(self.tmp, ignore_errors=True)

    # -- helpers ----------------------------------------------------------- #

    def _start(self):
        G, stats = ggserve.load(self.graph_path, self.manifest_path)
        self.state = ggserve.State(self.graph_path, self.manifest_path)
        self.state.install(G, stats, ggserve._safe_key(self.graph_path))
        self.httpd = ggserve.make_server(self.state, "127.0.0.1", 0)
        self.port = self.httpd.server_address[1]
        self.base = f"http://127.0.0.1:{self.port}"
        self.thread = threading.Thread(target=self.httpd.serve_forever, daemon=True)
        self.thread.start()
        return G, stats

    def _get(self, path):
        url = self.base + path
        try:
            with urllib.request.urlopen(url, timeout=10) as resp:
                return resp.status, resp.read().decode("utf-8")
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode("utf-8")

    # -- tests ------------------------------------------------------------- #

    def test_load_rewrites_paths(self):
        G, stats = ggserve.load(self.graph_path, self.manifest_path)

        self.assertEqual(G.nodes["alpha:a"]["source_file"],
                         f"{self.expected_alpha}/internal/a.go")
        self.assertEqual(G.nodes["alpha:b"]["source_file"],
                         f"{self.expected_alpha}/internal/b.go")
        self.assertEqual(G.nodes["zeta:z"]["source_file"], "zeta:z.go")

        self.assertEqual(stats["nodes"], 3)
        self.assertEqual(stats["edges"], 2)
        self.assertEqual(stats["repos"], 1)

    def test_http_routes(self):
        self._start()

        code, body = self._get("/health")
        self.assertEqual(code, 200)
        payload = json.loads(body)
        self.assertTrue(payload["ready"])
        self.assertEqual(payload["nodes"], 3)

        code, body = self._get("/query?q=AlphaService")
        self.assertEqual(code, 200)
        self.assertTrue(body.startswith("# global graph"), body[:80])

        code, body = self._get("/query")
        self.assertEqual(code, 400)
        self.assertTrue(body.startswith("usage:"), body)

        code, body = self._get("/explain?node=ZetaClient")
        self.assertEqual(code, 200)
        self.assertIn("Repo: zeta", body)

        code, body = self._get("/nonsense")
        self.assertEqual(code, 404)


class LeanLoadTest(unittest.TestCase):
    """_load_lean / _slim / _explain / _cap_caches internals."""

    def _load(self, graph):
        tmp = tempfile.TemporaryDirectory(prefix="ggserve-lean-")
        self.addCleanup(tmp.cleanup)
        path = os.path.join(tmp.name, "graph.json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(graph, fh)
        return ggserve._load_lean(path)

    @staticmethod
    def _base_graph(**overrides):
        graph = {
            "directed": False,
            "multigraph": False,
            "graph": {},
            "nodes": [{"id": "a"}, {"id": "b"}],
            "links": [{"source": "a", "target": "b", "relation": "calls"}],
        }
        graph.update(overrides)
        return graph

    def test_undirected_load_stamps_src_tgt(self):
        graph = {
            "directed": False,
            "multigraph": False,
            "graph": {},
            "nodes": [{"id": "x"}, {"id": "y"}, {"id": "z"}],
            "links": [
                {"source": "x", "target": "y", "relation": "calls"},
                # file markers already present, flipped vs source/target:
                {"source": "y", "target": "z", "relation": "calls",
                 "_src": "z", "_tgt": "y"},
            ],
        }
        G = self._load(graph)

        self.assertFalse(G.is_directed())

        plain = G.get_edge_data("x", "y")
        self.assertEqual(plain["_src"], "x")
        self.assertEqual(plain["_tgt"], "y")

        # The markers already in the file win, even when flipped.
        flipped = G.get_edge_data("y", "z")
        self.assertEqual(flipped["_src"], "z")
        self.assertEqual(flipped["_tgt"], "y")

    def test_explain_arrows_follow_src(self):
        graph = {
            "directed": True,
            "multigraph": False,
            "graph": {},
            "nodes": [
                {"id": "a", "label": "Alpha", "source_file": "a.go",
                 "source_location": "L1"},
                {"id": "b", "label": "Beta", "source_file": "b.go",
                 "source_location": "L2"},
                {"id": "c", "label": "Gamma", "source_file": "c.go",
                 "source_location": "L3"},
            ],
            "links": [
                {"source": "a", "target": "b", "relation": "calls"},
                {"source": "c", "target": "a", "relation": "imports"},
            ],
        }
        G = self._load(graph)
        out = ggserve._explain(G, "Alpha")
        lines = out.splitlines()

        outgoing = next(
            i for i, ln in enumerate(lines) if ln.startswith("  -> calls Beta")
        )
        incoming = next(
            i for i, ln in enumerate(lines) if ln.startswith("  <- imports Gamma")
        )
        self.assertLess(outgoing, incoming)

    def test_set_cache_cap(self):
        G = self._load(self._base_graph())
        G.graph["_trigram_index"] = {
            "ids": [],
            "postings": {},
            "set_cache": {
                str(i): {i} for i in range(ggserve.SET_CACHE_MAX + 1)
            },
        }
        ggserve._cap_caches(G)
        self.assertEqual(G.graph["_trigram_index"]["set_cache"], {})

        G2 = self._load(self._base_graph())
        G2.graph["_trigram_index"] = {
            "ids": [],
            "postings": {},
            "set_cache": {
                str(i): {i} for i in range(ggserve.SET_CACHE_MAX)
            },
        }
        ggserve._cap_caches(G2)
        self.assertEqual(
            len(G2.graph["_trigram_index"]["set_cache"]),
            ggserve.SET_CACHE_MAX,
        )

        ggserve._cap_caches(None)  # must not raise

        G3 = self._load(self._base_graph())
        self.assertNotIn("_trigram_index", G3.graph)
        ggserve._cap_caches(G3)  # must not raise

    def test_slimming_keeps_printed_attrs(self):
        nodes = [{
            "id": "n1",
            "label": "Alpha",
            "source_file": "a.go",
            "source_location": "L1",
            "community": "1",
            "community_name": "core",
            "repo": "r1",
            "file_type": "go",
            "norm_label": "alpha",
            "_origin": "file",
            "local_id": 7,
        }]
        # Equal repo strings, built separately, must intern to one object.
        for nid in ("n2", "n3", "n4", "n5", "n6", "n7"):
            nodes.append({"id": nid, "label": nid, "repo": "".join(["re", "po"])})

        links = [
            {"source": "n1", "target": "n2", "relation": "calls",
             "confidence": "EXTRACTED", "confidence_score": 0.9,
             "weight": 2.0, "context": "ctx", "source_file": "a.go",
             "source_location": "L1", "_origin": "file"},
            {"source": "n1", "target": "n3", "relation": "calls", "weight": 1.0},
            {"source": "n1", "target": "n4", "relation": "calls", "weight": 0.5},
            {"source": "n1", "target": "n5", "relation": "calls",
             "confidence": "EXTRACTED", "confidence_score": 1.0},
            {"source": "n1", "target": "n6", "relation": "calls",
             "confidence": "INFERRED", "confidence_score": 0.55},
            {"source": "n1", "target": "n7", "relation": "calls",
             "confidence": "INFERRED", "confidence_score": 0.8},
        ]
        G = self._load({
            "directed": False, "multigraph": False, "graph": {},
            "nodes": nodes, "links": links,
        })

        nd = G.nodes["n1"]
        for key in ("label", "source_file", "source_location", "community",
                    "community_name", "repo", "file_type", "norm_label"):
            self.assertIn(key, nd)
        self.assertNotIn("_origin", nd)
        self.assertNotIn("local_id", nd)

        e1 = G.get_edge_data("n1", "n2")
        for key in ("relation", "confidence", "context", "source_file",
                    "source_location", "_src", "_tgt"):
            self.assertIn(key, e1)
        self.assertNotIn("_origin", e1)
        self.assertEqual(e1["confidence_score"], 0.9)

        self.assertNotIn("weight", G.get_edge_data("n1", "n3"))
        self.assertEqual(G.get_edge_data("n1", "n4")["weight"], 0.5)

        self.assertNotIn("confidence_score", G.get_edge_data("n1", "n5"))
        self.assertNotIn("confidence_score", G.get_edge_data("n1", "n6"))
        self.assertEqual(G.get_edge_data("n1", "n7")["confidence_score"], 0.8)

        self.assertIs(G.nodes["n2"]["repo"], G.nodes["n3"]["repo"])


def _reference_explain(G, node):
    """The pre-W18 _explain, verbatim in behaviour: two graphify searches."""
    from graphify.serve import _find_node, find_node_ambiguity
    ids = _find_node(G, node)
    if not ids:
        return f"No node matching '{node}' found."
    rivals = find_node_ambiguity(G, node)
    if rivals:
        out = [f"Ambiguous: '{node}' matches {len(rivals)} nodes in different files."]
        for rid in rivals:
            data = G.nodes.get(rid, {})
            out.append(f"  {data.get('source_file', '')}")
            out.append(f"    id: {rid}")
        out.append("Retry with the node id.")
        return "\n".join(out) + "\n"
    nid = ids[0]
    data = G.nodes.get(nid, {})
    out = [
        f"Node: {data.get('label', nid)}",
        f"  ID: {nid}",
        f"  Source: {data.get('source_file', '')} {data.get('source_location', '')}",
        f"  Repo: {data.get('repo', '')}",
        f"  Community: {data.get('community', '')}",
    ]
    outgoing, incoming = [], []
    for n in G.neighbors(nid):
        ed = G.get_edge_data(nid, n) or {}
        if n == nid:
            outgoing.append(n)
            incoming.append(n)
        elif ed.get("_src", nid) == nid:
            outgoing.append(n)
        else:
            incoming.append(n)
    shown = [(nid, n, "->") for n in outgoing] + [(n, nid, "<-") for n in incoming]
    for u, v, arrow in shown[:40]:
        shown_id = v if arrow == "->" else u
        rel = (G.get_edge_data(u, v) or {}).get("relation", "")
        nd = G.nodes.get(shown_id, {})
        out.append(
            f"  {arrow} {rel} {nd.get('label', shown_id)} "
            f"[{nd.get('source_file', '')} {nd.get('source_location', '')}]"
        )
    return "\n".join(out) + "\n"


class ExplainAuditTest(unittest.TestCase):
    """W18 parity, W32 wordless input, W19 failed-reload backoff."""

    def _graph(self):
        nodes = [
            {"id": "hub", "label": "Hub", "source_file": "hub.go", "source_location": "L1"},
            {"id": "m1", "label": "MetricsPort", "source_file": "a/m.go", "source_location": "L3"},
            {"id": "m2", "label": "MetricsPort", "source_file": "b/m.go", "source_location": "L4"},
            {"id": "self", "label": "Selfie", "source_file": "s.go", "source_location": "L9"},
        ]
        links = [{"source": "self", "target": "self", "relation": "calls"}]
        for i in range(60):
            nodes.append({"id": f"o{i}", "label": f"Out{i}", "source_file": f"o{i}.go",
                          "source_location": f"L{i}"})
            links.append({"source": "hub", "target": f"o{i}", "relation": "calls"})
        for i in range(5):
            nodes.append({"id": f"i{i}", "label": f"In{i}", "source_file": f"i{i}.go",
                          "source_location": f"L{i}"})
            links.append({"source": f"i{i}", "target": "hub", "relation": "imports"})
        links.append({"source": "i0", "target": "m1", "relation": "uses"})
        graph = {"directed": True, "multigraph": False, "graph": {},
                 "nodes": nodes, "links": links}
        tmp = tempfile.TemporaryDirectory(prefix="ggserve-explain-")
        self.addCleanup(tmp.cleanup)
        path = os.path.join(tmp.name, "graph.json")
        with open(path, "w", encoding="utf-8") as fh:
            json.dump(graph, fh)
        return ggserve._load_lean(path)

    def test_explain_matches_reference(self):
        G = self._graph()
        for q in ["Hub", "hub", "MetricsPort", "m1", "Out1", "Out", "In0", "In",
                  "Selfie", "nothing-here", "o5", "Metrics"]:
            with self.subTest(q=q):
                self.assertEqual(ggserve._explain(G, q), _reference_explain(G, q))

    def test_explain_wordless_is_usage(self):
        G = self._graph()
        # The function itself must not raise on a wordless node...
        self.assertIn("No node matching", ggserve._explain(G, "!!"))
        # ...and the route answers 400 usage, not 500.
        state = ggserve.State("/nonexistent", "/nonexistent")
        state.install(G, {}, None)
        httpd = ggserve.make_server(state, "127.0.0.1", 0)
        t = threading.Thread(target=httpd.serve_forever, daemon=True)
        t.start()
        self.addCleanup(lambda: (httpd.shutdown(), httpd.server_close()))
        url = f"http://127.0.0.1:{httpd.server_address[1]}/explain?node=!!"
        with self.assertRaises(urllib.error.HTTPError) as cm:
            urllib.request.urlopen(url, timeout=10)
        self.assertEqual(cm.exception.code, 400)
        self.assertTrue(cm.exception.read().decode().startswith("usage:"))

    def test_failed_reload_backs_off(self):
        from unittest import mock
        tmp = tempfile.TemporaryDirectory(prefix="ggserve-reload-")
        self.addCleanup(tmp.cleanup)
        path = os.path.join(tmp.name, "g.json")
        with open(path, "w") as fh:
            fh.write("good")
        calls = []

        def fake_load(gp, mp):
            with open(gp) as fh:
                body = fh.read()
            calls.append(body)
            if body.startswith("bad"):
                raise ValueError("corrupt")
            return object(), {"body": body}

        state = ggserve.State(path, "/nonexistent")
        stop = threading.Event()
        with mock.patch.object(ggserve, "load", fake_load), \
                mock.patch.object(ggserve, "_trim_memory", lambda: None):
            t = threading.Thread(target=ggserve.reloader_loop,
                                 args=(state, 0.01, 0.0, stop), daemon=True)
            t.start()
            time.sleep(0.1)
            with open(path, "w") as fh:
                fh.write("bad-1")
            time.sleep(1.0)
            bad = [c for c in calls if c == "bad-1"]
            # ~100 polls in that second; doubling backoff allows only a handful.
            self.assertGreaterEqual(len(bad), 1)
            self.assertLessEqual(len(bad), 8, f"{len(bad)} loads of an unchanged corrupt file")
            with open(path, "w") as fh:
                fh.write("good-2")
            deadline = time.time() + 2
            while time.time() < deadline and state.stats.get("body") != "good-2":
                time.sleep(0.01)
            stop.set()
            t.join(timeout=2)
        self.assertEqual(state.stats.get("body"), "good-2")
        self.assertTrue(state.ready)

    def _reloader(self, path, fake_load):
        from unittest import mock
        state = ggserve.State(path, "/nonexistent")
        stop = threading.Event()
        patches = [mock.patch.object(ggserve, "load", fake_load),
                   mock.patch.object(ggserve, "_trim_memory", lambda: None)]
        for p in patches:
            p.start()
            self.addCleanup(p.stop)
        t = threading.Thread(target=ggserve.reloader_loop,
                             args=(state, 0.01, 0.0, stop), daemon=True)
        t.start()

        def finish():
            stop.set()
            t.join(timeout=2)
        self.addCleanup(finish)
        deadline = time.time() + 2
        while time.time() < deadline and not state.ready:
            time.sleep(0.01)
        self.assertTrue(state.ready)
        return state

    def test_oversize_reload_keeps_the_loaded_graph(self):
        """W19: a file past graphify's size cap can never load, so the reload
        must not release the good graph first."""
        try:
            from graphify.serve import check_graph_file_size_cap
        except ImportError:
            self.skipTest("graphify is not importable")
        from unittest import mock
        tmp = tempfile.TemporaryDirectory(prefix="ggserve-cap-")
        self.addCleanup(tmp.cleanup)
        path = os.path.join(tmp.name, "g.json")
        with open(path, "w") as fh:
            fh.write("good")

        def fake_load(gp, mp):  # the real load's cap check, then a stub graph
            check_graph_file_size_cap(Path(gp).resolve())
            with open(gp) as fh:
                return object(), {"body": fh.read()}

        env = mock.patch.dict(os.environ, {"GRAPHIFY_MAX_GRAPH_BYTES": "64"})
        env.start()
        self.addCleanup(env.stop)
        state = self._reloader(path, fake_load)
        with open(path, "w") as fh:
            fh.write("x" * 200)
        time.sleep(0.5)
        self.assertTrue(state.ready, "an oversize file released the loaded graph")
        self.assertEqual(state.stats.get("body"), "good")

    def test_revert_to_the_loaded_key_after_a_failed_reload(self):
        """W19: release() must forget the key, or a file restored to the key
        of the graph it released (cp -p, mv back) is never loaded again."""
        tmp = tempfile.TemporaryDirectory(prefix="ggserve-revert-")
        self.addCleanup(tmp.cleanup)
        path = os.path.join(tmp.name, "g.json")
        with open(path, "w") as fh:
            fh.write("good")
        k1 = os.stat(path).st_mtime_ns

        def fake_load(gp, mp):
            with open(gp) as fh:
                body = fh.read()
            if body.startswith("bad"):
                raise ValueError("corrupt")
            return object(), {"body": body}

        def replace(body, ns=None):  # atomically: the poller never sees a torn file
            tmp_path = path + ".tmp"
            with open(tmp_path, "w") as fh:
                fh.write(body)
            if ns is not None:
                os.utime(tmp_path, ns=(ns, ns))
            os.replace(tmp_path, path)

        state = self._reloader(path, fake_load)
        replace("bad!")  # same size, new mtime
        deadline = time.time() + 2
        while time.time() < deadline and state.ready:
            time.sleep(0.01)
        self.assertFalse(state.ready)
        replace("good", k1)  # back to exactly the released key
        deadline = time.time() + 2
        while time.time() < deadline and not state.ready:
            time.sleep(0.01)
        self.assertTrue(state.ready, "a revert to the released key was never reloaded")


if __name__ == "__main__":
    unittest.main()
