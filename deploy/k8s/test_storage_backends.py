"""只读巡检使用本地响应夹具，测试不连接集群。"""
import contextlib
import io
import json
import subprocess
import unittest
from unittest.mock import Mock, patch

import storage_backends as check


def fixture():
    settings = {"defaults": {
        "cluster.routing.allocation.disk.threshold_enabled": "true",
        "cluster.routing.allocation.disk.watermark.low": "85%",
        "cluster.routing.allocation.disk.watermark.high": "90%",
        "cluster.routing.allocation.disk.watermark.flood_stage": "95%",
    }, "persistent": {}, "transient": {}}
    stats = {"_nodes": {"total": 1, "successful": 1, "failed": 0}, "nodes": {
        "a": {"fs": {"data": [{"total_in_bytes": 100, "available_in_bytes": 22}]}}}}
    return settings, stats, {"blocks": {}}


class BackendsTest(unittest.TestCase):
    def search(self, responses, status=200):
        args = ["opensearch", "--url", "https://search.test:9200", "--auth-file", "fake"]
        out = io.StringIO()
        with patch.object(check.Path, "read_text", return_value="read:secret"), \
                patch.object(check.http.client, "HTTPSConnection") as client, contextlib.redirect_stdout(out):
            connection = client.return_value
            connection.getresponse.side_effect = [Mock(status=status, read=Mock(return_value=json.dumps(x).encode()))
                                                   for x in responses]
            result = check.main(args)
            self.assertTrue(all(c.args[0] == "GET" for c in connection.request.call_args_list))
        self.assertNotIn("secret", out.getvalue())
        return result

    def test_watermark_and_blocks(self):
        self.assertEqual(self.search(fixture()), 0)
        settings, stats, state = fixture()
        key = "cluster.routing.allocation.disk.watermark.low"
        settings["persistent"][key] = "0.76"
        self.assertEqual(self.search([settings, stats, state]), 1)
        settings["transient"][key] = "80%"
        self.assertEqual(self.search([settings, stats, state]), 0)
        settings["transient"]["cluster.routing.allocation.disk.threshold_enabled"] = "false"
        self.assertEqual(self.search([settings, stats, state]), 1)
        settings["transient"].pop("cluster.routing.allocation.disk.threshold_enabled")
        state["blocks"] = {"indices": {"secret-index": {"12": {"levels": ["write"]}}}}
        self.assertEqual(self.search([settings, stats, state]), 1)
        state["blocks"] = {"global": {"6": {"levels": ["write", "metadata_write"]}}}
        self.assertEqual(self.search([settings, stats, state]), 1)
        for level, value in zip(("low", "high", "flood_stage"), ("23b", "10b", "5b")):
            settings["transient"][f"cluster.routing.allocation.disk.watermark.{level}"] = value
        self.assertEqual(self.search([settings, stats, {"blocks": {}}]), 1)

    def test_incomplete_or_failed(self):
        settings, stats, state = fixture()
        for response in ([{}, stats, state], [settings, stats, {}], [settings, {}, state],
                         [settings, stats, {"blocks": {"global": {"5": {}}}}]):
            self.assertEqual(self.search(response), 2)
        self.assertEqual(self.search(fixture(), status=403), 2)
        self.assertEqual(self.search(fixture(), status=302), 2)
        stats["_nodes"]["failed"] = 1
        self.assertEqual(self.search([settings, stats, state]), 2)
        stats["_nodes"]["failed"] = 0
        stats["nodes"]["a"]["fs"]["data"] = []
        self.assertEqual(self.search([settings, stats, state]), 2)

    def test_temporal(self):
        args = ["temporal", "--address", "localhost:17233", "--namespace", "default"]
        info = {"name": "default", "state": "NAMESPACE_STATE_REGISTERED"}
        for ttl, expected in (("2592000s", 0), ("86400s", 1), (None, 2), ("secret", 2)):
            data = {"namespaceInfo": info, "config": {"workflowExecutionRetentionTtl": ttl}}
            out = io.StringIO()
            with patch.object(check.subprocess, "check_output", return_value=json.dumps(data)) as cli, \
                    contextlib.redirect_stdout(out):
                self.assertEqual(check.main(args), expected)
                self.assertEqual(cli.call_args.args[0][:4], ["temporal", "operator", "namespace", "describe"])
                self.assertNotIn("secret", out.getvalue())
        with patch.object(check.subprocess, "check_output", side_effect=subprocess.TimeoutExpired("temporal", 10)), \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(check.main(args), 2)


if __name__ == "__main__":
    unittest.main()
