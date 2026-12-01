import json
import re
import time

from .incus_test_vm import IncusTestVM, IncusOSException, util

def TestIncusOSAPIApplicationsIncus(install_image):
    test_name = "incusos-api-applications-incus"
    test_seed = {
        "install.json": "{}",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version)

        # Test top-level /1.0/applications endpoint.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus":
            raise IncusOSException("expected the incus application to be installed")

        # Get current application state
        result = vm.APIRequest("/1.0/applications/incus")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        state = result["metadata"]["state"]
        if not state["initialized"]:
            raise IncusOSException("incus application isn't initialized")

        if state["version"] != os_version:
            raise IncusOSException("incus application version mismatch (%s vs %s)" % (state["version"], os_version))

        # Enable debug logging and verify the daemon gets restarted with it
        config = result["metadata"]["config"]
        config["logging"]["debug"] = True

        result = vm.APIRequest("/1.0/applications/incus", method="PUT", body=json.dumps({"config": config}), use_unix_socket=True)
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        for _ in range(60):
            if vm.RunCommand("pgrep", "-f", "incusd .* --debug", check=False).returncode == 0:
                break

            time.sleep(1)
        else:
            raise IncusOSException("incus daemon isn't running with debug logging")

        vm.RunCommand("/opt/incus/lib/systemd/incusd", "waitready", "--timeout=120")

        result = vm.APIRequest("/1.0/applications/incus")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if not result["metadata"]["config"]["logging"]["debug"]:
            raise IncusOSException("debug logging isn't enabled")

        # Verify we can't install more than one primary application
        result = vm.APIRequest("/1.0/applications", method="POST", body="""{"name":"migration-manager"}""")
        if result["status_code"] == 200:
            raise IncusOSException("unexpected success adding second primary application")

        if result["error"] != "a primary application is already installed":
            raise IncusOSException("unexpected error message: " + result["error"])

        # For testing, create an empty test file that should be included in the backup/restore steps
        vm.RunCommand("touch", "/var/lib/incus/test-file")

        # Generate a backup for the incus application
        backup_archive = vm.APIRequest("/1.0/applications/incus/:backup", method="POST", return_raw_content=True)

        # Trigger a factory-reset
        result = vm.APIRequest("/1.0/applications/incus/:factory-reset", method="POST")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(10)

        vm.LogDoesntContain("incus-osd", "Failed to perform factory reset of application 'incus'")

        # Verify our test file is no longer present
        result = vm.RunCommand("stat", "/var/lib/incus/test-file", check=False)
        if result.returncode == 0:
            raise IncusOSException("file /var/lib/incus/test-file shouldn't exist")

        # Restore the application backup
        result = vm.APIRequest("/1.0/applications/incus/:restore", method="POST", body=backup_archive, content_type="application/x-tar")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(5)

        # Verify our test file is restored
        vm.RunCommand("stat", "/var/lib/incus/test-file")

        # Verify the primary application can't be stopped without the fallback listener
        result = vm.APIRequest("/1.0/applications/incus/:stop", method="POST")
        if result["status_code"] == 200:
            raise IncusOSException("unexpected success stopping the primary application")

        if result["error"] != "the fallback listener must be active before stopping the primary application":
            raise IncusOSException("unexpected error message: " + result["error"])

        # Verify cluster addresses can't be changed while Incus is running
        result = vm.APIRequest("/1.0/applications/incus/:action", method="POST", body="""{"action":"cluster-set-addresses","config":{"server01":"10.0.0.1:8443"}}""")
        if result["status_code"] == 200:
            raise IncusOSException("unexpected success changing cluster addresses")

        if result["error"] != "the Incus application must be stopped on all cluster members before changing addresses":
            raise IncusOSException("unexpected error message: " + result["error"])

        # Enable the fallback listener
        result = vm.APIRequest("/1.0/system/fallback-listener")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        config = result["metadata"]["config"]
        config["persistent"] = True

        # Verify the listener follows address changes and ignores the state sent by the client
        for port in ("8445", "8446"):
            config["listen_address"] = ":" + port

            result = vm.APIRequest("/1.0/system/fallback-listener", method="PUT", body=json.dumps({"config": config, "state": {"active": True}}))
            if result["status_code"] != 200:
                raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

            time.sleep(5)

            result = vm.APIRequest("/1.0/system/fallback-listener")
            if result["status_code"] != 200:
                raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

            if not result["metadata"]["state"]["active"]:
                raise IncusOSException("fallback listener isn't active")

            listening = vm.RunCommand("ss", "-Hltn").stdout.decode()
            if ":" + port + " " not in listening:
                raise IncusOSException("fallback listener isn't listening on port " + port)

        if ":8445 " in listening:
            raise IncusOSException("fallback listener is still listening on its previous port")

        # Stop the application
        result = vm.APIRequest("/1.0/applications/incus/:stop", method="POST")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(10)

        result = vm.RunCommand("systemctl", "is-active", "incus.service", check=False)
        if result.returncode == 0:
            raise IncusOSException("incus.service should be stopped")

        # Verify cluster addresses can't be changed on a standalone server
        result = vm.APIRequest("/1.0/applications/incus/:action", method="POST", body="""{"action":"cluster-set-addresses","config":{"server01":"10.0.0.1:8443"}}""", use_unix_socket=True)
        if result["status_code"] == 200:
            raise IncusOSException("unexpected success changing cluster addresses")

        if result["error"] != "this server isn't part of a cluster":
            raise IncusOSException("unexpected error message: " + result["error"])

        # Start the application
        result = vm.APIRequest("/1.0/applications/incus/:start", method="POST", use_unix_socket=True)
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        vm.RunCommand("systemctl", "is-active", "incus.service")

def TestIncusOSAPIApplicationsMigrationManager(install_image):
    test_name = "incusos-api-applications-migration-manager"
    test_seed = {
        "install.json": "{}",
        "applications.json": """{"applications":[{"name":"migration-manager"}]}"""
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version, application="migration-manager")

        # Test top-level /1.0/applications endpoint.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/migration-manager":
            raise IncusOSException("expected the migration manager application to be installed")

        # Get current application state
        result = vm.APIRequest("/1.0/applications/migration-manager")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        state = result["metadata"]["state"]
        if not state["initialized"]:
            raise IncusOSException("migration manager application isn't initialized")

        if state["version"] != os_version:
            raise IncusOSException("migration manager application version mismatch (%s vs %s)" % (state["version"], os_version))

        # For testing, create an empty test file that should be included in the backup/restore steps
        vm.RunCommand("touch", "/var/lib/migration-manager/test-file")

        # Generate a backup for the migration manager application
        backup_archive = vm.APIRequest("/1.0/applications/migration-manager/:backup", method="POST", return_raw_content=True)

        # Trigger a factory-reset
        result = vm.APIRequest("/1.0/applications/migration-manager/:factory-reset", method="POST")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(5)

        vm.LogDoesntContain("incus-osd", "Failed to perform factory reset of application 'migration-manager'")

        # Verify our test file is no longer present
        result = vm.RunCommand("stat", "/var/lib/migration-manager/test-file", check=False)
        if result.returncode == 0:
            raise IncusOSException("file /var/lib/migration-manager/test-file shouldn't exist")

        # Restore the application backup
        result = vm.APIRequest("/1.0/applications/migration-manager/:restore", method="POST", body=backup_archive, content_type="application/x-tar")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(5)

        # Verify our test file is restored
        vm.RunCommand("stat", "/var/lib/migration-manager/test-file")

def TestIncusOSAPIApplicationsOperationsCenter(install_image):
    test_name = "incusos-api-applications-operations-center"
    test_seed = {
        "install.json": "{}",
        "applications.json": """{"applications":[{"name":"operations-center"}]}"""
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version, application="operations-center")

        # Test top-level /1.0/applications endpoint.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/operations-center":
            raise IncusOSException("expected the operations center application to be installed")

        # Get current application state
        result = vm.APIRequest("/1.0/applications/operations-center")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        state = result["metadata"]["state"]
        if not state["initialized"]:
            raise IncusOSException("operations center application isn't initialized")

        if state["version"] != os_version:
            raise IncusOSException("operations center application version mismatch (%s vs %s)" % (state["version"], os_version))

        # For testing, create an empty test file that should be included in the backup/restore steps
        vm.RunCommand("touch", "/var/lib/operations-center/test-file")

        # Generate a backup for the operations center application
        backup_archive = vm.APIRequest("/1.0/applications/operations-center/:backup", method="POST", return_raw_content=True)

        # Trigger a factory-reset
        result = vm.APIRequest("/1.0/applications/operations-center/:factory-reset", method="POST")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # We need a really long sleep here. Operations Center takes a while to shutdown, although the factory reset
        # API call returns immediately. In local testing it took about 70 seconds for the reset process to complete.
        time.sleep(120)

        vm.LogDoesntContain("incus-osd", "Failed to perform factory reset of application 'operations-center'")

        # Verify our test file is no longer present
        result = vm.RunCommand("stat", "/var/lib/operations-center/test-file", check=False)
        if result.returncode == 0:
            raise IncusOSException("file /var/lib/operations-center/test-file shouldn't exist")

        # Restore the application backup
        result = vm.APIRequest("/1.0/applications/operations-center/:restore", method="POST", body=backup_archive, content_type="application/x-tar")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(30)

        # Verify our test file is restored
        vm.RunCommand("stat", "/var/lib/operations-center/test-file")

def TestIncusOSAPIApplicationsIncusCeph(install_image):
    test_name = "incusos-api-applications-incus-ceph"
    test_seed = {
        "install.json": "{}",
        "applications.json": """{"applications":[{"name":"incus-ceph"}]}"""
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version, application="incus-ceph")

        # Test top-level /1.0/applications endpoint.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Expect to see both incus and incus-linstor applications
        if len(result["metadata"]) != 2:
            raise IncusOSException("expected exactly two applications")

        if "/1.0/applications/incus-ceph" not in result["metadata"]:
            raise IncusOSException("expected the incus-ceph application to be installed")

        if "/1.0/applications/incus" not in result["metadata"]:
            raise IncusOSException("expected the incus application to be installed")

        # Get current application state
        result = vm.APIRequest("/1.0/applications/incus-ceph")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        state = result["metadata"]["state"]
        if not state["initialized"]:
            raise IncusOSException("incus-ceph application isn't initialized")

        if state["version"] != os_version:
            raise IncusOSException("incus-ceph application version mismatch (%s vs %s)" % (state["version"], os_version))

def TestIncusOSAPIApplicationsIncusLinstor(install_image):
    test_name = "incusos-api-applications-incus-linstor"
    test_seed = {
        "install.json": "{}",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version)

        # Test top-level /1.0/applications endpoint.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus":
            raise IncusOSException("expected the incus application to be installed")

        # Get current application state
        result = vm.APIRequest("/1.0/applications/incus")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        state = result["metadata"]["state"]
        if not state["initialized"]:
            raise IncusOSException("incus application isn't initialized")

        if state["version"] != os_version:
            raise IncusOSException("incus application version mismatch (%s vs %s)" % (state["version"], os_version))

        # Install incus-linstor via REST API
        result = vm.APIRequest("/1.0/applications", method="POST", body="""{"name":"incus-linstor"}""")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        vm.WaitExpectedLog("incus-osd", "Downloading application update application=incus-linstor channel=stable version="+os_version)
        vm.WaitExpectedLog("incus-osd", "Initializing application name=incus-linstor version=.+ \\["+os_version+"\\]", regex=True)

        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        # Expect to see both incus and incus-linstor applications
        if len(result["metadata"]) != 2:
            raise IncusOSException("expected exactly two applications")

        if "/1.0/applications/incus-linstor" not in result["metadata"]:
            raise IncusOSException("expected the incus-linstor application to be installed")

        if "/1.0/applications/incus" not in result["metadata"]:
            raise IncusOSException("expected the incus application to be installed")

        # Get current application state
        result = vm.APIRequest("/1.0/applications/incus-linstor")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        state = result["metadata"]["state"]
        if not state["initialized"]:
            raise IncusOSException("incus-linstor application isn't initialized")

        if state["version"] != os_version:
            raise IncusOSException("incus-linstor application version mismatch (%s vs %s)" % (state["version"], os_version))

def TestIncusOSAPIApplicationsRemove(install_image):
    test_name = "incusos-api-applications-remove"
    test_seed = {
        "install.json": "{}",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version)

        # Test top-level /1.0/applications endpoint.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus":
            raise IncusOSException("expected the incus application to be installed")

        # Cannot remove a primary application
        result = vm.APIRequest("/1.0/applications/incus/:remove", method="POST", body="""{"name":"incus"}""")
        if result["status_code"] == 200:
            raise IncusOSException("unexpected success removing primary application")

        if result["error"] != "cannot remove a primary application":
            raise IncusOSException("unexpected error message: " + result["error"])

        # Add then remove the "debug" application
        result = vm.APIRequest("/1.0/applications", method="POST", body="""{"name":"debug"}""")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(5)

        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 2:
            raise IncusOSException("expected exactly two applications")

        if "/1.0/applications/debug" not in result["metadata"]:
            raise IncusOSException("expected the debug application to be installed")

        result = vm.APIRequest("/1.0/applications/debug/:remove", method="POST")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        time.sleep(5)

        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus":
            raise IncusOSException("expected the incus application to be installed")

def TestIncusOSAPIApplicationsIncusUpgrade(install_image):
    test_name = "incusos-api-applications-incus-upgrade"
    test_seed = {
        "install.json": "{}",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    # Test downgrading Incus from Feature to LTS release (expected to fail).
    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version)

        # Verify that the Incus application is installed.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus":
            raise IncusOSException("expected the incus application to be installed")

        # Verify we cannot downgrade a Feature release of Incus to an LTS version.
        result = vm.APIRequest("/1.0/applications", method="POST", body="""{"name":"incus-lts-7.0"}""")
        if result["status_code"] == 200:
            raise IncusOSException("unexpected success downgrading Incus Feature release to LTS")

        if not re.search(r"unable to replace application 'incus' with 'incus-lts-7.0': current Incus version \(7\.\S+\) is too new to rollback to older LTS branch", result["error"]):
            raise IncusOSException("got unexpected error attempting to downgrade Incus: " + result["error"])

    test_seed = {
        "install.json": "{}",
        "applications.json": """{"applications":[{"name":"incus-lts-7.0"}]}""",
    }

    test_image, os_name, os_version, client_cert_name = util._prepare_test_image(install_image, test_seed)

    # Test upgrading Incus from LTS to Feature release.
    with IncusTestVM(os_name, test_name, test_image, client_cert_name) as vm:
        vm.WaitSystemReady(os_version, application="incus-lts-7.0")

        # Verify that the Incus LTS application is installed.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus-lts-7.0":
            raise IncusOSException("expected the incus LTS application to be installed")

        # Verify we can upgrade a LTS release of Incus to a Feature version.
        result = vm.APIRequest("/1.0/applications", method="POST", body="""{"name":"incus"}""")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        vm.WaitExpectedLog("incus-osd", "Preparing to replace Incus application 'incus-lts-7.0' with 'incus'")
        vm.WaitExpectedLog("incus-osd", "Downloading application update application=incus channel=")
        vm.WaitExpectedLog("incus-osd", "Reloading application name=incus version=")

        # Sleep to allow the daemon to start back up.
        time.sleep(5)

        # Verify that the LTS version is gone.
        result = vm.APIRequest("/1.0/applications")
        if result["status_code"] != 200:
            raise IncusOSException("unexpected status code %d: %s" % (result["error_code"], result["error"]))

        if len(result["metadata"]) != 1:
            raise IncusOSException("expected exactly one application")

        if result["metadata"][0] != "/1.0/applications/incus":
            raise IncusOSException("expected the incus application to be installed")
