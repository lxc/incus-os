import hashlib
import json
import os
import shutil
import socket
import subprocess
import tarfile
import tempfile
import time
import urllib.parse
import urllib.request

from .incus_test_vm import IncusTestVM, IncusOSException, util

PROMETHEUS_VERSION = "3.13.6"
PROMETHEUS_SHA256 = "19b5624e7a7af7459131b8187264e2bc9a00babc5400b556c73134307985e7af"

def TestIncusOSAPIMetrics(install_image):
    test_name = "incusos-api-metrics"
    test_seed = {
        "install.json": "{}",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version)

        # The metrics are served as text, not as a JSON response.
        result = vm.APIRequest("/1.0/metrics", return_raw_content=True)
        if b"incusos_info{" not in result:
            raise IncusOSException("incusos_info missing from /1.0/metrics")

        # Let a real Prometheus scrape IncusOS through the /os proxy, and Incus itself.
        with _Prometheus(vm.vm_ip, client_cert_name) as prom:
            prom.WaitUp("incusos")
            prom.WaitUp("incus")

            prom.ExpectValue('incusos_info{job="incusos",name="%s",version="%s"}' % (os_name, os_version), 1)
            prom.ExpectValue('incusos_update_needs_reboot{job="incusos"}', 0)
            prom.ExpectValue('incusos_security_secure_boot_enabled{job="incusos"}', 1)
            prom.ExpectValue('incusos_security_swtpm_in_use{job="incusos"}', 0)
            prom.ExpectValue('incusos_application_info{job="incusos",name="incus"}', 1)
            prom.ExpectValue('incusos_update_last_check_timestamp_seconds{job="incusos"} > 0', None)
            prom.ExpectValue('incusos_go_goroutines{job="incusos"} > 0', None)

            prom.ExpectValue('count(node_uname_info{job="incus"})', 1)

class _Prometheus:
    def __init__(self, vm_ip, client_cert_file):
        self.vm_ip = vm_ip
        self.client_cert_file = client_cert_file
        self.proc = None
        self.tmpdir = None

    def __enter__(self):
        """Start Prometheus with a scrape job for the IncusOS and Incus metrics of the VM."""

        binary = _get_prometheus()

        self.tmpdir = tempfile.mkdtemp(dir=os.getcwd())

        # Get a free local port for the Prometheus API.
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            self.port = s.getsockname()[1]

        job = {
            "scheme": "https",
            "scrape_interval": "2s",
            "scrape_timeout": "2s",
            # Older Incus releases send the proxied metrics with a JSON content type.
            "fallback_scrape_protocol": "PrometheusText0.0.4",
            "tls_config": {
                "cert_file": self.client_cert_file,
                "key_file": self.client_cert_file,
                "insecure_skip_verify": True,
            },
            "static_configs": [{"targets": [self.vm_ip + ":8443"]}],
        }

        config = {
            "scrape_configs": [
                dict(job, job_name="incusos", metrics_path="/os/1.0/metrics"),
                dict(job, job_name="incus", metrics_path="/1.0/metrics"),
            ],
        }

        # JSON is valid YAML.
        config_file = os.path.join(self.tmpdir, "prometheus.yml")
        with open(config_file, "w") as f:
            json.dump(config, f)

        self.proc = subprocess.Popen([binary, "--config.file=" + config_file, "--storage.tsdb.path=" + os.path.join(self.tmpdir, "data"), "--web.listen-address=127.0.0.1:" + str(self.port)], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)

        return self

    def __exit__(self, exc_type, exc_value, traceback):
        """Stop Prometheus and remove its data."""

        self.proc.terminate()

        try:
            self.proc.wait(timeout=30)
        except subprocess.TimeoutExpired:
            self.proc.kill()

        shutil.rmtree(self.tmpdir, ignore_errors=True)

    def Query(self, query):
        """Run an instant query and return the resulting samples."""

        url = "http://127.0.0.1:%d/api/v1/query?query=%s" % (self.port, urllib.parse.quote(query))

        try:
            with urllib.request.urlopen(url, timeout=10) as resp:
                result = json.loads(resp.read())
        except OSError:
            # Prometheus is still starting.
            if self.proc.poll() is not None:
                raise IncusOSException("Prometheus exited", self.proc.stderr.read().decode("utf-8").split("\n"))

            return []

        return result["data"]["result"]

    def WaitUp(self, job, timeout=120):
        """Wait for Prometheus to have scraped the job successfully."""

        self.ExpectValue('up{job="%s"}' % job, 1, timeout)

    def ExpectValue(self, query, value, timeout=60):
        """Wait for a query to return a single sample, with the given value if not None."""

        start = time.time()

        while True:
            samples = self.Query(query)
            if len(samples) == 1 and (value is None or float(samples[0]["value"][1]) == value):
                return

            if time.time() - start > timeout:
                targets = self.Query('up')
                raise IncusOSException("query '%s' returned %s instead of a single sample with value %s (targets: %s)" % (query, samples, value, targets))

            time.sleep(1)

def _get_prometheus():
    """Download Prometheus if needed and return the path of its binary."""

    name = "prometheus-" + PROMETHEUS_VERSION + ".linux-amd64"
    binary = os.path.join(os.getcwd(), name, "prometheus")

    if os.path.exists(binary):
        return binary

    url = "https://github.com/prometheus/prometheus/releases/download/v" + PROMETHEUS_VERSION + "/" + name + ".tar.gz"

    with tempfile.NamedTemporaryFile(dir=os.getcwd()) as f:
        with urllib.request.urlopen(url) as resp:
            shutil.copyfileobj(resp, f)

        f.seek(0)
        if hashlib.file_digest(f, "sha256").hexdigest() != PROMETHEUS_SHA256:
            raise IncusOSException("bad checksum for " + url)

        f.seek(0)
        with tarfile.open(fileobj=f) as tar:
            tar.extractall(os.getcwd(), members=[m for m in tar.getmembers() if m.name == name + "/prometheus"], filter="data")

    return binary
