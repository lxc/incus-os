import json

from .incus_test_vm import IncusTestVM, IncusOSException, util

def TestIncusOSAPISystemPower(install_image):
    test_name = "incusos-api-system-power"
    test_seed = {
        "install.json": "{}",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version)

        # Get current power configuration.
        result = vm.APIRequest("/1.0/system/power")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Configuration should be empty.
        if result["metadata"]["config"] != {}:
            raise IncusOSException("wasn't expecting a populated power config")

        # Put the configuration back unchanged.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps(result["metadata"]))
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Send invalid scaling governor.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps({"config": {"cpu": {"scaling_governor": "invalid"}}}))
        if result["error_code"] != 400:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Verify the invalid configuration is not saved.
        result = vm.APIRequest("/1.0/system/power")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if result["metadata"]["config"] != {}:
            raise IncusOSException("invalid config was applied")

        # Send invalid screen blank timeout.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps({"config": {"screen": {"blank_timeout": 61}}}))
        if result["error_code"] != 400:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Set a screen blank timeout.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps({"config": {"screen": {"blank_timeout": 10}}}))
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Verify the screen blank timeout is applied.
        result = vm.APIRequest("/1.0/system/power")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if result["metadata"]["state"]["screen"]["blank_timeout"] != 10:
            raise IncusOSException("screen blank timeout wasn't applied")

        # Frequency boosting isn't available in the VMs.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps({"config": {"cpu": {"frequency_boosting": "disabled"}}}))
        if result["error_code"] != 400:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Verify the invalid configuration is not saved.
        result = vm.APIRequest("/1.0/system/power")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if result["metadata"]["config"] != {"screen": {"blank_timeout": 10}}:
            raise IncusOSException("invalid config was applied")

        # Send a PCI device which doesn't exist.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps({"config": {"pci": [{"pci_address": "0000:ff:1f.7", "runtime_power_management": "disabled"}]}}))
        if result["error_code"] != 400:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Enable runtime power management on the host bridge.
        result = vm.APIRequest("/1.0/system/power", method="PUT", body=json.dumps({"config": {"pci": [{"pci_address": "0000:00:00.0", "runtime_power_management": "enabled"}]}}))
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Verify the runtime power management setting is applied.
        result = vm.APIRequest("/1.0/system/power")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if result["metadata"]["state"]["pci"][0]["runtime_power_management"] != "enabled":
            raise IncusOSException("PCI runtime power management wasn't applied")
