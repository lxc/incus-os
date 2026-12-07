var certificateURLs = [];

function certificate() {
    // Send the request.
    fetch("/1.0/certificate", {
        method: "GET",
    }).then(response => response.json()).then(function(response) {
        if (response.status_code != 200) {
            alert("Unable to get generated certificate");
            return;
        }

        // Set the certificate.
        document.getElementById("applicationClientCertificate").value = response.metadata.certificate;

        // Download the various files onto the client.
        const blobCert = new Blob([response.metadata.certificate], {type: 'application/x-pem-file'});
        const blobKey = new Blob([response.metadata.key], {type: 'application/x-pem-file'});

        const byteString = window.atob(response.metadata.pfx);
        var bytesPfx = new ArrayBuffer(byteString.length);
        var ia = new Uint8Array(bytesPfx);
        for (var i = 0; i < byteString.length; i++) {
            ia[i] = byteString.charCodeAt(i);
        }

        const blobPfx = new Blob([bytesPfx], {type: 'application/x-pkcs12'});

        // Release the files from any previously generated certificate.
        certificateURLs.forEach(url => window.URL.revokeObjectURL(url));
        certificateURLs = [];

        const files = [
            [blobCert, "certificateLinkCrt"],
            [blobKey, "certificateLinkKey"],
            [blobPfx, "certificateLinkPfx"],
        ];

        const links = files.map(function(file) {
            const url = window.URL.createObjectURL(file[0]);
            certificateURLs.push(url);

            const link = document.getElementById(file[1]);
            link.href = url;

            return link;
        });

        // Download staggered as Safari drops back-to-back programmatic downloads.
        const startDownloads = function() {
            links.forEach(function(link, i) {
                setTimeout(function() {
                    link.click();
                }, i * 500);
            });
        };

        // Wait for the modal to be visible, unless it's already showing from a previous generation.
        const modalElement = document.getElementById("certificateModal");
        if (modalElement.classList.contains("show")) {
            startDownloads();
        } else {
            modalElement.addEventListener("shown.bs.modal", startDownloads, {once: true});
        }

        bootstrap.Modal.getOrCreateInstance(modalElement).show();
    });
}

function download() {
    req = {
        "seeds": {}
    };

    // Validate image type.
    if (document.getElementById("imageTypeISO").checked) {
        req.type = "iso";
    } else if (document.getElementById("imageTypeUSB").checked) {
        req.type = "raw";
    } else {
        alert("Missing image type");
        return;
    }

    // Validate image architecture.
    if (document.getElementById("imageArchitectureX86_64").checked) {
        req.architecture = "x86_64";
    } else if (document.getElementById("imageArchitectureAARCH64").checked) {
        req.architecture = "aarch64";
    } else {
        alert("Missing image architecture");
        return;
    }

    // Validate image application.
    app = "";
    if (document.getElementById("imageApplicationIncus").checked) {
        app = "incus";
    } else if (document.getElementById("imageApplicationIncusLTS").checked) {
        app = "incus-lts-7.0";
    } else if (document.getElementById("imageApplicationOperationsCenter").checked) {
        app = "operations-center";
    } else if (document.getElementById("imageApplicationMigrationManager").checked) {
        app = "migration-manager";
    } else {
        alert("Missing image application");
        return;
    }

    // Validate release channel.
    if (document.getElementById("imageChannel").value != "") {
        req.channel = document.getElementById("imageChannel").value;
    }

    // Check for offline installation.
    if (document.getElementById("imageOffline").checked) {
        req.offline = true;
    }

    // Validate client certificate.
    if (document.getElementById("applicationClientCertificate").value == "") {
        alert("Missing client certificate");
        return;
    }

    // Generate installation seed.
    if (document.getElementById("imageUsageInstallation").checked) {
        install = {
            "version": "1"
        };

        if (document.getElementById("imageForceInstall").checked) {
            install.force_install = true;
        }

        if (document.getElementById("imageForceInstallConfirmation").value != "") {
            install.force_install_confirmation = document.getElementById("imageForceInstallConfirmation").value;
        }

        if (document.getElementById("imageForceReboot").checked) {
            install.force_reboot = true;
        }

        install.target = {
            "id": document.getElementById("imageInstallTarget").value,
            "bus": document.getElementById("imageInstallBus").value,
            "min_size": document.getElementById("imageInstallMinimum").value,
            "max_size": document.getElementById("imageInstallMaximum").value,
            "sort_order": "",
        };

        if (document.getElementById("imageInstallSelectSmallest").checked) {
            install.target.sort_order = "smallest";
        } else if (document.getElementById("imageInstallSelectLargest").checked) {
            install.target.sort_order = "largest";
        }

        if (document.getElementById("installSecurityNoTPM").checked) {
            install.security = {
                "missing_tpm": true
            };
        } else if (document.getElementById("installSecurityNoSecureBoot").checked) {
            install.security = {
                "missing_secure_boot": true
            };
        }

        req.seeds.install = install;
    }

    // Add the network seed if provided.
    if (document.getElementById("networkConfiguration").value != "") {
        network = jsyaml.load(document.getElementById("networkConfiguration").value);

        req.seeds.network = network;
    }

    // Generate application seed.
    req.seeds.applications = {
       "version": "1",
       "applications": [{"name": app}]
    };

    // Add the BIRD application and its configuration, if requested.
    birdConfig = document.getElementById("applicationBirdConfig").value;
    if (birdConfig.trim() != "" && !document.getElementById("applicationBird").checked) {
        alert("A BIRD configuration requires the BIRD application");
        return;
    }

    if (document.getElementById("applicationBird").checked) {
        req.seeds.applications.applications.push({"name": "bird"});

        if (birdConfig.trim() != "") {
            req.seeds.bird = {
                "version": "1",
                "config": birdConfig
            };
        }
    }

    hasOIDC = false;
    if (document.getElementById("applicationOIDCIssuer").value != "" && document.getElementById("applicationOIDCClientID").value != "") {
        hasOIDC = true;
    }

    if (app == "incus" || app == "incus-lts-7.0") {
        var certificate = {
            "name": "admin",
            "type": "client",
            "description": "Initial admin client",
            "certificate": document.getElementById("applicationClientCertificate").value
        };

        incus = {
            "version": "1",
            "preseed": {
                "certificates": [certificate]
            }
        };

        if (document.getElementById("applicationDefaults").checked) {
            incus.apply_defaults = true;
        }

        if (hasOIDC) {
            var config = {
                "oidc.issuer": document.getElementById("applicationOIDCIssuer").value,
                "oidc.client.id": document.getElementById("applicationOIDCClientID").value
            };

            if (document.getElementById("applicationOIDCClaim").value != "") {
                config["oidc.claim"] = document.getElementById("applicationOIDCClaim").value;
            }

            if (document.getElementById("applicationOIDCScopes").value != "") {
                config["oidc.scopes"] = document.getElementById("applicationOIDCScopes").value;
            }

            incus.preseed.config = config;
        }

        req.seeds.incus = incus;
    } else {
        appSeed = {
            "version": "1",
            "trusted_client_certificates": [document.getElementById("applicationClientCertificate").value]
        };

        if (hasOIDC) {
            var oidc = {
                "issuer": document.getElementById("applicationOIDCIssuer").value,
                "client_id": document.getElementById("applicationOIDCClientID").value
            };

            if (document.getElementById("applicationOIDCClaim").value != "") {
                oidc.claim = document.getElementById("applicationOIDCClaim").value;
            }

            if (document.getElementById("applicationOIDCScopes").value != "") {
                oidc.scopes = document.getElementById("applicationOIDCScopes").value;
            }

            appSeed.preseed = {};
            appSeed.preseed.system_security = {};
            appSeed.preseed.system_security.oidc = oidc;
        }

        req.seeds[app] = appSeed;
    }

    // Send the request.
    fetch("/1.0/images", {
        method: "POST",
        body: JSON.stringify(req),
        headers: {
            "Content-Type": "application/json"
        }
    }).then(response => response.json()).then(function(response) {
        if (response.status_code != 200) {
            alert("Unable to generate the requested image");
            return;
        }

        const aImage = document.createElement("a");
        aImage.href = document.location.origin+response.metadata.image;
        aImage.download = "";
        aImage.click();

        if (response.metadata.resources) {
            const aResources = document.createElement("a");
            aResources.href = document.location.origin+response.metadata.resources;
            aResources.download = "";
            aResources.click();
        }
    });
}

;(function () {
    const htmlElement = document.querySelector("html");
    if (htmlElement.getAttribute("data-bs-theme") === 'auto') {
        function updateTheme() {
            document.querySelector("html").setAttribute("data-bs-theme",
                window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
        }

        window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', updateTheme);
        updateTheme();
    }
})();

function oidc() {
    var modalDialog = new bootstrap.Modal(document.getElementById("oidcModal"), {});
    modalDialog.show();
}

function oidcGenerate() {
    // Send the request.
    fetch("/1.0/oidc?username="+document.getElementById("oidcModalUsername").value, {
        method: "GET",
    }).then(response => response.json()).then(function(response) {
        if (response.status_code != 200) {
            alert("Unable to get generate an OIDC client, make sure the username is valid");
            return;
        }

        // Set the fields.
        document.getElementById("applicationOIDCIssuer").value = response.metadata.issuer;
        document.getElementById("applicationOIDCClientID").value = response.metadata.client_id;
        document.getElementById("applicationOIDCClaim").value = "preferred_username";
        document.getElementById("applicationOIDCScopes").value = "openid,offline_access";

        var modalDialog = new bootstrap.Modal(document.getElementById("oidcModal"), {});
        modalDialog.hide();
    });
}
