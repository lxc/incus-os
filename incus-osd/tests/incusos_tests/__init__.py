from inspect import getmembers, isfunction

from . import tests_certificate_e2e, tests_flasher_tool, tests_incusos_api, tests_incusos_api_applications, \
    tests_incusos_api_debug, tests_incusos_api_metrics, tests_incusos_api_services, tests_incusos_api_system, tests_incusos_api_system_backup, \
    tests_incusos_api_system_logging, tests_incusos_api_system_network, tests_incusos_api_system_power, \
    tests_incusos_api_system_provider, tests_incusos_api_system_reset, tests_incusos_api_system_resources, \
    tests_incusos_api_system_security, tests_incusos_api_system_storage, tests_incusos_api_system_storage_local_pool, \
    tests_incusos_live, tests_recovery, tests_upgrade

from .install import tests_secureboot_disabled, tests_multipath, tests_smoke, tests_swtpm, tests_system_checks

from .seed import test_external_seed, test_applications, test_install, test_kernel, test_network, test_provider, \
    test_security, test_storage, test_update

class IncusOSTests:
    def __init__(self, prior_image_img, current_image_img, current_image_iso):
        self.prior_image_img = prior_image_img
        self.current_image_img = current_image_img
        self.current_image_iso = current_image_iso

    def GetTests(self):
        # Basic system upgrade tests that depend on starting with a release prior to the current one
        upgrade_tests = [tests_upgrade]

        # Tests that rely on the ISO install image
        iso_install_tests = [tests_smoke]

        # The bulk of the tests for IncusOS
        core_tests = [
            # Test running IncusOS live from a large enough drive
            tests_incusos_live,

            # IncusOS API tests
            tests_incusos_api,
            tests_incusos_api_applications,
            tests_incusos_api_debug,
            tests_incusos_api_metrics,
            tests_incusos_api_services,
            tests_incusos_api_system,
            tests_incusos_api_system_backup,
            tests_incusos_api_system_logging,
            tests_incusos_api_system_network,
            tests_incusos_api_system_power,
            tests_incusos_api_system_provider,
            tests_incusos_api_system_reset,
            tests_incusos_api_system_resources,
            tests_incusos_api_system_security,
            tests_incusos_api_system_storage,
            tests_incusos_api_system_storage_local_pool,

            # Test recovery from external media
            tests_recovery,
        ]

        # Test the flasher-tool utility
        flasher_tool_tests = [tests_flasher_tool]

        # Tests specifically related to installation
        install_tests = [
            # Basic system pre-install checks
            tests_system_checks,

            # Baseline install smoke tests
            tests_smoke,

            # Test use of swtpm
            tests_swtpm,

            # Test disabling Secure Boot
            tests_secureboot_disabled,

            # Test installing on multipath
            tests_multipath,
        ]

        # Tests exercising the various seeds supported by IncusOS; application-specific seeds
        # are pretty well tested when the trusted client TLS certificate is injected into each
        # VM, so they aren't specifically tested here.
        seed_tests = [
            test_external_seed,
            test_applications,
            test_install,
            test_kernel,
            test_network,
            test_provider,
            test_security,
            test_storage,
            test_update,
        ]

        ret = []

        ret.extend(self._get_tests(install_tests, self.current_image_img))
        ret.extend(self._get_tests(core_tests, self.current_image_img))
        ret.extend(self._get_tests(seed_tests, self.current_image_img))
        ret.extend(self._get_tests(upgrade_tests, self.prior_image_img))
        ret.extend(self._get_tests(iso_install_tests, self.current_image_iso))
        ret.extend(self._get_tests(flasher_tool_tests, ""))

        return ret

    def _get_tests(self, modules, image):
        ext = "img" if image.endswith(".img") else "iso"

        ret = []

        for mod in modules:
            for name, fn in getmembers(mod, isfunction):
                if not name.startswith("Test"):
                    continue

                if ext == "iso" and name.endswith("ReadonlyImage"):
                    continue

                ret.append([name + "/" + ext, fn, image])

        return ret

class CertificateTests:
    def __init__(self, prior_image_img):
        self.prior_image_img = prior_image_img

    def GetTests(self):
        ret = []

        for name, fn in getmembers(tests_certificate_e2e, isfunction):
            if not name.startswith("Test"):
                continue

            ret.append([name, fn, self.prior_image_img])

        return ret
