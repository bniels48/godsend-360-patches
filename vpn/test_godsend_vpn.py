"""Offline tests for godsend-vpn. Run: python3 -m unittest vpn/test_godsend_vpn.py -v

Nothing here touches the network, iptables or systemd: `run` is replaced by a
recorder, and the config/state paths point at a temporary directory.
"""
import importlib.machinery
import importlib.util
import io
import json
import os
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
loader = importlib.machinery.SourceFileLoader("godsend_vpn", os.path.join(HERE, "godsend-vpn"))
spec = importlib.util.spec_from_loader("godsend_vpn", loader)
vpn = importlib.util.module_from_spec(spec)
loader.exec_module(vpn)

PRIV = "A" * 43 + "="
PUB = "B" * 43 + "="
SERVER_KEY = "C" * 43 + "="
SECRET = 'pa"ss\\wo rd$(touch /tmp/x)@/etc/shadow<'

ROUTES = (
    "10.0.0.0/24 dev eth0 proto kernel scope link src 10.0.0.56\n"
    "10.103.8.117 dev pia scope link\n"
)

SERVERLIST = json.dumps({"regions": [
    {"id": "ca_toronto", "name": "CA Toronto", "country": "CA", "geo": False, "offline": False,
     "servers": {"wg": [{"ip": "45.89.249.238", "cn": "Server-10958-8a"}, {"ip": "192.208.14.191", "cn": "Server-10995-13a"}]}},
    {"id": "aus_melbourne", "name": "AU Melbourne", "country": "AU", "geo": False, "offline": False,
     "servers": {"wg": [{"ip": "1.2.3.4", "cn": "Server-1-1a"}]}},
    {"id": "down", "name": "Down", "country": "XX", "offline": True, "servers": {"wg": [{"ip": "1.2.3.5", "cn": "x"}]}},
    {"id": "nowg", "name": "No WireGuard", "country": "XX", "servers": {"ovpnudp": []}},
    {"id": "BAD ID;", "name": "Bad", "country": "XX", "servers": {"wg": [{"ip": "1.2.3.6", "cn": "y"}]}},
    {"id": "badip", "name": "Bad IP", "country": "XX", "servers": {"wg": [{"ip": "not-an-ip", "cn": "z"}]}},
]}) + "\nSIGNATURE-LINE-IGNORED\n"


class Recorder:
    """Stands in for vpn.run and records every command and stdin."""

    def __init__(self, handler=None):
        self.calls = []
        self.handler = handler

    def __call__(self, cmd, stdin=None, timeout=30):
        self.calls.append((list(cmd), stdin))
        if self.handler:
            reply = self.handler(list(cmd), stdin)
            if reply is not None:
                return reply
        return 0, "", ""

    def commands(self):
        return [" ".join(c) for c, _ in self.calls]


class Base(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.patches = [
            mock.patch.object(vpn, "CONF", os.path.join(self.tmp.name, "pia.conf")),
            mock.patch.object(vpn, "STATE_DIR", os.path.join(self.tmp.name, "state")),
            mock.patch.object(vpn, "LOCK_PATH", os.path.join(self.tmp.name, "lock")),
            mock.patch.object(vpn.time, "sleep", lambda _s: None),
        ]
        for patch in self.patches:
            patch.start()
            self.addCleanup(patch.stop)
        vpn._bypass_depth = 0


class InputTests(Base):
    def test_username_region_password_validation(self):
        self.assertEqual(vpn.validate_username("p1234567"), "p1234567")
        for bad in ("", "p 1", "p;rm", "a" * 65, None, "x\ny"):
            with self.assertRaises(vpn.VPNError):
                vpn.validate_username(bad)
        self.assertEqual(vpn.validate_region("ca_toronto"), "ca_toronto")
        for bad in ("", "CA Toronto", "../x", "a" * 41, None):
            with self.assertRaises(vpn.VPNError):
                vpn.validate_region(bad)
        self.assertEqual(vpn.validate_password(SECRET), SECRET)
        for bad in ("", "a\nb", "a\rb", "a\x00b", "x" * 257, None):
            with self.assertRaises(vpn.VPNError):
                vpn.validate_password(bad)

    def test_curl_quote_escapes_and_rejects_control_characters(self):
        self.assertEqual(vpn.curl_quote('a"b\\c'), 'a\\"b\\\\c')
        self.assertEqual(vpn.curl_quote("a\tb"), "a\\tb")
        for bad in ("a\nb", "a\rb", "a\x00b", "a\x7fb"):
            with self.assertRaises(vpn.VPNError):
                vpn.curl_quote(bad)


class ConfTests(Base):
    KEY = {"peer_ip": "10.103.8.117", "server_key": SERVER_KEY, "ip": "45.89.249.238", "port": 1337, "cn": "Server-10958-8a"}

    def test_conf_has_kill_switch_dns_and_peer(self):
        text = vpn.build_conf("CA Toronto", self.KEY, PRIV, "10.0.0.0/24")
        self.assertIn("Address = 10.103.8.117/32", text)
        self.assertIn("PrivateKey = " + PRIV, text)
        self.assertIn("DNS = 94.140.14.14, 94.140.15.15", text)
        self.assertNotIn("10.0.0.242", text)  # PIA's DNS sits inside the LAN
        self.assertIn("PostUp = iptables -I OUTPUT ! -o %i -m mark ! --mark $(wg show %i fwmark) -m addrtype ! --dst-type LOCAL -j REJECT; iptables -I OUTPUT -d 10.0.0.0/24 -j ACCEPT", text)
        self.assertIn("PreDown = iptables -D OUTPUT ! -o %i", text)
        self.assertIn("Endpoint = 45.89.249.238:1337", text)
        self.assertIn("AllowedIPs = 0.0.0.0/0", text)
        self.assertIn("PublicKey = " + SERVER_KEY, text)

    def test_region_name_cannot_inject_config_lines(self):
        text = vpn.build_conf("Evil\n[Peer]\nEndpoint = 6.6.6.6:1", self.KEY, PRIV, "10.0.0.0/24")
        lines = text.splitlines()
        self.assertTrue(lines[0].startswith("#"))  # newlines were stripped, so it stays on the comment line
        self.assertEqual([l for l in lines[1:] if l.startswith("[Peer]")], ["[Peer]"])
        self.assertEqual([l for l in lines if l.startswith("Endpoint")], ["Endpoint = 45.89.249.238:1337"])

    def test_lan_subnet_ignores_the_tunnel_and_picks_the_home_network(self):
        with mock.patch.object(vpn, "run", Recorder(lambda c, s: (0, ROUTES, "") if c[:2] == ["ip", "-o"] else None)):
            self.assertEqual(vpn.lan_subnet(), "10.0.0.0/24")

    def test_lan_subnet_falls_back_to_existing_conf_then_fails_closed(self):
        with open(vpn.CONF, "w") as handle:
            handle.write("PostUp = iptables -I OUTPUT -d 192.168.7.0/24 -j ACCEPT\n")
        with mock.patch.object(vpn, "run", Recorder(lambda c, s: (0, "", ""))):
            self.assertEqual(vpn.lan_subnet(), "192.168.7.0/24")
            os.unlink(vpn.CONF)
            with self.assertRaises(vpn.VPNError):
                vpn.lan_subnet()

    def test_backups_are_pruned_to_the_newest_few(self):
        for index in range(8):
            with open("%s.bak-2026010%d-000000" % (vpn.CONF, index), "w") as handle:
                handle.write("old")
        with open(vpn.CONF, "w") as handle:
            handle.write("current")
        self.assertEqual(vpn.backup_conf(), "current")
        names = sorted(n for n in os.listdir(self.tmp.name) if ".bak-" in n)
        self.assertEqual(len(names), vpn.KEEP_BACKUPS)
        self.assertEqual(oct(os.stat(os.path.join(self.tmp.name, names[-1])).st_mode & 0o777), "0o600")

    def test_install_conf_is_private_and_atomic(self):
        vpn.install_conf("hello")
        self.assertEqual(open(vpn.CONF).read(), "hello")
        self.assertEqual(oct(os.stat(vpn.CONF).st_mode & 0o777), "0o600")
        self.assertEqual([n for n in os.listdir(self.tmp.name) if n.startswith(".pia-")], [])


class PiaApiTests(Base):
    def test_parse_regions_keeps_only_usable_wireguard_regions(self):
        regions = vpn.parse_regions(SERVERLIST.split("\n", 1)[0])
        self.assertEqual([r["id"] for r in regions], ["aus_melbourne", "ca_toronto"])  # sorted by name, junk dropped
        self.assertEqual(regions[1]["wg"][0], {"ip": "45.89.249.238", "cn": "Server-10958-8a"})

    def test_parse_regions_rejects_garbage(self):
        for bad in ("", "not json", "{}", json.dumps({"regions": []})):
            with self.assertRaises(vpn.VPNError):
                vpn.parse_regions(bad)

    def test_token_success_and_failures(self):
        good = {"token": "t" * 64}
        with mock.patch.object(vpn, "bypass_curl", return_value=(200, json.dumps(good))):
            self.assertEqual(vpn.get_token("p1", "pw"), "t" * 64)
        with mock.patch.object(vpn, "bypass_curl", return_value=(401, json.dumps({"message": "bad"}))):
            with self.assertRaises(vpn.VPNError) as caught:
                vpn.get_token("p1", "pw")
            self.assertEqual(caught.exception.code, "login")
        with mock.patch.object(vpn, "bypass_curl", return_value=(429, "")):
            with self.assertRaises(vpn.VPNError) as caught:
                vpn.get_token("p1", "pw")
            self.assertIn("too many", str(caught.exception))
        with mock.patch.object(vpn, "bypass_curl", return_value=(503, "")):
            with self.assertRaises(vpn.VPNError) as caught:
                vpn.get_token("p1", "pw")
            self.assertEqual(caught.exception.code, "network")
        with mock.patch.object(vpn, "bypass_curl", return_value=(200, json.dumps({"token": "x\nINJECT"}))):
            with self.assertRaises(vpn.VPNError):
                vpn.get_token("p1", "pw")  # a token with odd characters is refused outright

    def test_add_key_accepts_a_good_reply_and_rejects_bad_ones(self):
        server = {"ip": "45.89.249.238", "cn": "Server-10958-8a"}
        good = {"status": "OK", "peer_ip": "10.103.8.117", "server_key": SERVER_KEY, "server_port": 1337}
        with mock.patch.object(vpn, "bypass_curl", return_value=(200, json.dumps(good))) as curl:
            key = vpn.add_key(server, "t" * 64, PUB)
            options = "\n".join(curl.call_args[0][0])
        self.assertEqual(key["peer_ip"], "10.103.8.117")
        self.assertIn('connect-to = "Server-10958-8a::45.89.249.238:"', options)
        self.assertIn("cacert", options)
        self.assertIn('url = "https://Server-10958-8a:1337/addKey"', options)
        for patch in ({"status": "ERROR", "message": "Login failed!"}, dict(good, peer_ip="10.0.0.1\nX"), dict(good, server_key="short"),
                      dict(good, server_port=0), dict(good, server_port="abc"), {"status": "OK"}):
            with mock.patch.object(vpn, "bypass_curl", return_value=(200, json.dumps(patch))):
                with self.assertRaises(vpn.VPNError):
                    vpn.add_key(server, "t" * 64, PUB)

    def test_curl_failures_become_readable_errors(self):
        with mock.patch.object(vpn, "run", Recorder(lambda c, s: (6, "", ""))):
            with self.assertRaises(vpn.VPNError) as caught:
                vpn.bypass_curl(['url = "https://x"'])
        self.assertIn("look up", str(caught.exception))

    def test_regions_cache_is_used_then_refreshed_and_stale_beats_nothing(self):
        fetches = []

        def fake_curl(options, timeout=40):
            fetches.append(1)
            return 200, SERVERLIST

        with mock.patch.object(vpn, "bypass_curl", fake_curl), mock.patch.object(vpn, "bypass_rules", mock.MagicMock()):
            first = vpn.load_regions()
            self.assertEqual(len(first), 2)
            vpn.load_regions()
            self.assertEqual(len(fetches), 1)  # second call came from the cache
            vpn.load_regions(force=True)
            self.assertEqual(len(fetches), 2)
        cache = json.load(open(os.path.join(vpn.STATE_DIR, "regions.json")))
        cache["fetched_at"] = 0
        json.dump(cache, open(os.path.join(vpn.STATE_DIR, "regions.json"), "w"))
        with mock.patch.object(vpn, "bypass_curl", side_effect=vpn.VPNError("network", "down")), mock.patch.object(vpn, "bypass_rules", mock.MagicMock()):
            self.assertEqual(len(vpn.load_regions()), 2)  # stale cache returned instead of failing


class TunnelTests(Base):
    def test_tunnel_status_parses_wg_dump(self):
        import time as real_time
        dump = "priv\tpub\t1\toff\npeer\t(none)\t45.89.249.238:1337\t0.0.0.0/0\t%d\t10\t20\t25\n" % (int(real_time.time()) - 30)
        with mock.patch.object(vpn, "run", Recorder(lambda c, s: (0, dump, ""))):
            status = vpn.tunnel_status()
        self.assertTrue(status["connected"])
        self.assertEqual(status["endpoint"], "45.89.249.238:1337")
        self.assertLess(status["handshake_age"], 60)
        stale = dump.replace("\t%d\t" % (int(real_time.time()) - 30), "\t0\t")
        with mock.patch.object(vpn, "run", Recorder(lambda c, s: (0, stale, ""))):
            status = vpn.tunnel_status()
        self.assertTrue(status["interface_up"])
        self.assertFalse(status["connected"])
        with mock.patch.object(vpn, "run", Recorder(lambda c, s: (1, "", "no such device"))):
            self.assertFalse(vpn.tunnel_status()["interface_up"])


class SwitchTests(Base):
    def setUp(self):
        super().setUp()
        with open(vpn.CONF, "w") as handle:
            handle.write("OLD CONFIG\n")

    def test_swap_order_keeps_the_kill_switch_closed_and_cleans_up(self):
        rec = Recorder()
        with mock.patch.object(vpn, "run", rec), mock.patch.object(vpn, "verify_tunnel"):
            vpn.switch_config("NEW CONFIG\n", "OLD CONFIG\n", "10.0.0.0/24", lambda m: None)
        cmds = rec.commands()
        guard_on = [i for i, c in enumerate(cmds) if c.startswith("iptables -I") and vpn.GUARD_COMMENT in c]
        stop = cmds.index("systemctl stop wg-quick@pia")
        start = cmds.index("systemctl start wg-quick@pia")
        guard_off = [i for i, c in enumerate(cmds) if c.startswith("iptables -D") and vpn.GUARD_COMMENT in c]
        self.assertEqual(len(guard_on), 2)
        self.assertTrue(max(guard_on) < stop < start < min(guard_off))
        self.assertEqual(open(vpn.CONF).read(), "NEW CONFIG\n")

    def test_failed_verification_restores_the_previous_config(self):
        rec = Recorder()
        with mock.patch.object(vpn, "run", rec), \
                mock.patch.object(vpn, "verify_tunnel", side_effect=vpn.VPNError("verify", "The new tunnel never connected to PIA.")):
            with self.assertRaises(vpn.VPNError) as caught:
                vpn.switch_config("NEW CONFIG\n", "OLD CONFIG\n", "10.0.0.0/24", lambda m: None)
        self.assertIn("previous config was put back", str(caught.exception))
        self.assertEqual(open(vpn.CONF).read(), "OLD CONFIG\n")
        self.assertEqual(rec.commands().count("systemctl start wg-quick@pia"), 2)
        self.assertTrue(any(c.startswith("iptables -D") and vpn.GUARD_COMMENT in c for c in rec.commands()))  # guard removed even on failure


class ApplyTests(Base):
    def make_handler(self, tunnel_connected=False):
        import time as real_time

        def handler(cmd, stdin):
            if cmd[:3] == ["id", "-u", vpn.BYPASS_USER]:
                return 0, "999\n", ""
            if cmd[:2] == ["wg", "genkey"]:
                return 0, PRIV + "\n", ""
            if cmd[:2] == ["wg", "pubkey"]:
                return 0, PUB + "\n", ""
            if cmd[:2] == ["wg", "show"]:
                if tunnel_connected:
                    return 0, "priv\tpub\t1\toff\npeer\t(none)\t1.2.3.4:1337\t0.0.0.0/0\t%d\t1\t1\t25\n" % (int(real_time.time()) - 10), ""
                return 1, "", ""
            if cmd[:2] == ["ip", "-o"]:
                return 0, ROUTES, ""
            if cmd[:2] == ["wg-quick", "strip"]:
                return 0, "", ""
            if cmd[0] == "runuser":
                config = stdin or ""
                if "api/client/v2/token" in config:
                    return 0, json.dumps({"token": "t" * 64}) + "\n200", ""
                if "serverlist" in config:
                    return 0, SERVERLIST + "\n200", ""
                if "addKey" in config:
                    return 0, json.dumps({"status": "OK", "peer_ip": "10.103.8.117", "server_key": SERVER_KEY, "server_port": 1337}) + "\n200", ""
            if cmd[:2] == ["pgrep", "-x"]:
                return 1, "", ""
            return None

        return handler

    def run_apply(self, rec, **kwargs):
        with mock.patch.object(vpn, "run", rec), mock.patch.object(vpn, "verify_tunnel"), \
                mock.patch.object(vpn, "jobs_active", return_value=kwargs.pop("jobs", False)):
            return vpn.apply("p1234567", kwargs.pop("password", SECRET), "ca_toronto", **kwargs)

    def test_full_apply_writes_conf_state_and_never_exposes_the_password(self):
        rec = Recorder(self.make_handler())
        result = self.run_apply(rec)
        self.assertTrue(result["ok"])
        conf = open(vpn.CONF).read()
        self.assertIn("Endpoint = 45.89.249.238:1337", conf)  # first server of the region
        self.assertIn("Address = 10.103.8.117/32", conf)
        self.assertNotIn(SECRET, conf)
        state = vpn.load_state()
        self.assertEqual((state["username"], state["region"], state["active_region"]), ("p1234567", "ca_toronto", "ca_toronto"))
        self.assertNotIn("password", json.dumps(state))
        # the password is only ever handed to curl on stdin, quoted
        for cmd, _ in rec.calls:
            for part in cmd:
                self.assertNotIn(SECRET, part)
                self.assertNotIn("pa", part.replace("pass", "") if False else "") if False else None
        stdin_with_secret = [s for _, s in rec.calls if s and "password=" in s]
        self.assertEqual(len(stdin_with_secret), 1)
        self.assertIn(vpn.curl_quote("password=" + SECRET), stdin_with_secret[0])
        self.assertIn("form-string", stdin_with_secret[0])  # never `form`, which would read a file for a password starting with @ or <
        # the backup of the old config exists only if there was one
        self.assertFalse(any(n.startswith("pia.conf.bak-") for n in os.listdir(self.tmp.name)))

    def test_login_failure_changes_nothing_and_saves_nothing(self):
        def handler(cmd, stdin):
            if cmd[0] == "runuser" and "api/client/v2/token" in (stdin or ""):
                return 0, json.dumps({"message": "Invalid"}) + "\n401", ""
            return self.make_handler()(cmd, stdin)

        rec = Recorder(handler)
        with open(vpn.CONF, "w") as handle:
            handle.write("KEEP ME\n")
        with self.assertRaises(vpn.VPNError) as caught:
            self.run_apply(rec)
        self.assertEqual(caught.exception.code, "login")
        self.assertEqual(open(vpn.CONF).read(), "KEEP ME\n")
        self.assertEqual(vpn.load_state(), {})
        self.assertNotIn("systemctl stop wg-quick@pia", rec.commands())  # the tunnel was never touched

    def test_bypass_rules_are_always_removed(self):
        rec = Recorder(self.make_handler())
        self.run_apply(rec)
        cmds = rec.commands()
        added = [c for c in cmds if c.startswith("iptables -I OUTPUT 1 -m owner")]
        removed = [c for c in cmds if c.startswith("iptables -D OUTPUT -m owner")]
        self.assertEqual(len(added), 1)
        self.assertGreaterEqual(len(removed), 1)
        self.assertTrue(any(c.startswith("ip rule add uidrange 999-999") for c in cmds))
        self.assertTrue(any(c.startswith("ip rule del uidrange 999-999") for c in cmds))
        self.assertEqual(vpn._bypass_depth, 0)

    def test_busy_guard_only_blocks_a_healthy_tunnel(self):
        with self.assertRaises(vpn.VPNError) as caught:
            self.run_apply(Recorder(self.make_handler(tunnel_connected=True)), jobs=True)
        self.assertEqual(caught.exception.code, "busy")
        # a dead tunnel means nothing can be running, so renewing is allowed
        self.assertTrue(self.run_apply(Recorder(self.make_handler(tunnel_connected=False)), jobs=True)["ok"])
        # and the caller can insist
        self.assertTrue(self.run_apply(Recorder(self.make_handler(tunnel_connected=True)), jobs=True, force=True)["ok"])

    def test_falls_through_to_the_next_server_when_one_refuses(self):
        attempts = []
        base = self.make_handler()

        def handler(cmd, stdin):
            if cmd[0] == "runuser" and "addKey" in (stdin or ""):
                attempts.append(stdin)
                if len(attempts) == 1:
                    return 0, json.dumps({"status": "ERROR", "message": "busy"}) + "\n200", ""
            return base(cmd, stdin)

        self.run_apply(Recorder(handler))
        self.assertEqual(len(attempts), 2)
        self.assertIn("192.208.14.191", open(vpn.CONF).read())


class ServeTests(Base):
    def call(self, request, **patches):
        out = io.StringIO()
        with mock.patch.object(vpn, "apply", **patches.get("apply", {"return_value": {"ok": True, "region": "x", "region_name": "X", "server": "s"}})), \
                mock.patch.object(vpn, "info", return_value={"installed": True, "regions": []}):
            vpn.serve(io.StringIO(json.dumps(request) + "\n"), out)
        return [json.loads(line) for line in out.getvalue().splitlines()]

    def test_info_and_apply_and_errors(self):
        self.assertEqual(self.call({"cmd": "info"})[-1]["type"], "result")
        self.assertTrue(self.call({"cmd": "apply", "username": "p1", "password": "x", "region": "ca_toronto"})[-1]["ok"])
        failed = self.call({"cmd": "apply"}, apply={"side_effect": vpn.VPNError("login", "nope")})[-1]
        self.assertEqual((failed["ok"], failed["code"], failed["error"]), (False, "login", "nope"))
        self.assertFalse(self.call({"cmd": "wipe"})[-1]["ok"])
        out = io.StringIO()
        vpn.serve(io.StringIO("not json\n"), out)
        self.assertFalse(json.loads(out.getvalue())["ok"])

    def test_unexpected_errors_do_not_leak_details(self):
        result = self.call({"cmd": "apply"}, apply={"side_effect": RuntimeError("boom with secret")})[-1]
        self.assertEqual(result["code"], "internal")
        self.assertNotIn("secret", result["error"])

    def test_progress_lines_are_streamed_before_the_result(self):
        def fake_apply(username, password, region, force=False, log=None):
            log("step one")
            return {"ok": True, "region": region, "region_name": "R", "server": "s"}

        out = io.StringIO()
        with mock.patch.object(vpn, "apply", fake_apply):
            vpn.serve(io.StringIO(json.dumps({"cmd": "apply", "username": "p1", "password": "x", "region": "r"}) + "\n"), out)
        lines = [json.loads(line) for line in out.getvalue().splitlines()]
        self.assertEqual([l["type"] for l in lines], ["log", "result"])


if __name__ == "__main__":
    unittest.main()
