#!/usr/bin/python3

import glob
import gzip
import json
import os
import os.path
import platform
import re
import requests
import shutil
import subprocess
import tarfile

# Detect architecture string for tofu providers
ARCH = platform.machine()
if ARCH == "x86_64":
    ARCH = "amd64"
elif ARCH == "aarch64":
    ARCH = "arm64"
else:
    raise("Unsupported architecture " + ARCH)

# Architecture string as used by multiarch paths
MACHINE = platform.machine()

# The NVIDIA driver is the only application that doesn't get built from a git repository
NVIDIA_DRIVER = "nvidia-driver"

applications = {}
with open("applications.json", "r") as f:
    applications = json.load(f)

# Some targets only exist on a specific architecture
for application in applications.values():
    application["install_targets"] += application.get("install_targets_" + MACHINE, [])

images = [
    ["base", ["incus-osd", "kpx", "linux-firmware-base", "netbird", "tailscale"]],
    ["gpu-support", [
        "linux-firmware-gpu",
        NVIDIA_DRIVER,
        "nvidia-open-gpu-kernel-modules"]
    ],
    ["migration-manager", [
        "lego",
        "migration-manager"]
    ],
    ["openfga", [
        "openfga",
        "openfga-sync"]
    ],
    ["operations-center", [
        "lego",
        "opentofu",
        "operations-center",
        "terraform-provider-incus",
        "terraform-provider-null",
        "terraform-provider-random",
        "terraform-provider-time"]
    ]
]

def build(artifact):
    version = applications[artifact]["version"]
    repo = applications[artifact]["repo"]
    directory = applications[artifact].get("directory", artifact)

    # Apply version substitutions before doing anything else
    for values in applications[artifact]["build_targets"]:
        for i in range(0, len(values)):
            values[i] = values[i].replace("@TAG@", version)
            values[i] = values[i].replace("@VERSION@", version.removeprefix("v"))
    for values in applications[artifact]["install_targets"]:
        values[0] = values[0].replace("@TAG@", version)
        values[1] = values[1].replace("@TAG@", version)
        values[0] = values[0].replace("@VERSION@", version.removeprefix("v"))
        values[1] = values[1].replace("@VERSION@", version.removeprefix("v"))
        values[0] = values[0].replace("@ARCH@", ARCH)
        values[1] = values[1].replace("@ARCH@", ARCH)
        values[0] = values[0].replace("@MACHINE@", MACHINE)
        values[1] = values[1].replace("@MACHINE@", MACHINE)
    for values in applications[artifact].get("rename_targets", []):
        values[0] = values[0].replace("@TAG@", version)
        values[1] = values[1].replace("@TAG@", version)
        values[0] = values[0].replace("@VERSION@", version.removeprefix("v"))
        values[1] = values[1].replace("@VERSION@", version.removeprefix("v"))

    targets = applications[artifact]["build_targets"]

    # The NVIDIA driver is only distributed as a self-extracting installer
    if artifact == NVIDIA_DRIVER:
        download_extract_nvidia_driver(artifact, directory, version)
        create_application_manifest(artifact, version)

        return

    # Clone/update the git repo
    is_commit = re.fullmatch("[0-9a-f]{40}", version) is not None
    if os.path.isdir(directory):
        subprocess.run(["git", "reset", "--hard"], cwd=directory, check=True)
        if version == "main":
            subprocess.run(["git", "pull"], cwd=directory, check=True)
        elif is_commit:
            subprocess.run(["git", "fetch", "--depth", "1", "origin", version], cwd=directory, check=True)
            subprocess.run(["git", "checkout", version], cwd=directory, check=True)
        else:
            subprocess.run(["git", "fetch", "--depth", "1", "origin", version+":refs/tags/"+version], cwd=directory, check=True)
            subprocess.run(["git", "checkout", version], cwd=directory, check=True)
    else:
        if is_commit:
            subprocess.run(["git", "clone", repo, directory, "--depth", "1"], check=True)
            subprocess.run(["git", "fetch", "--depth", "1", "origin", version], cwd=directory, check=True)
            subprocess.run(["git", "checkout", version], cwd=directory, check=True)
        else:
            subprocess.run(["git", "clone", repo, directory, "--depth", "1", "-b", version], check=True)

    # Handle git submodules
    if applications[artifact].get("submodules", False):
        subprocess.run(["git", "submodule", "init"], cwd=directory, check=True)
        subprocess.run(["git", "submodule", "update"], cwd=directory, check=True)

    # Apply any patches
    for patch in applications[artifact].get("patches", []):
        subprocess.run(["patch", "-p1", "-i", patch], cwd=directory, check=True)

    # Build the targets
    for target in targets:
        subprocess.run(["go", "build", *target], cwd=directory, check=True)

    if applications[artifact].get("download_ui"):
        subprocess.run(["rm", "-rf", "ui"], cwd=directory, check=True)
        download_extract_github_asset("https://github.com/FuturFusion/" + artifact + "/releases/download/" + version + "/ui.tar.gz", os.path.join(directory, "ui"))

    # Conditionally download the Migration Manager worker image if performing an x86_64 build
    if artifact == "migration-manager" and ARCH == "amd64":
        subprocess.run(["rm", "-f", "worker-x86_64.img"], cwd=directory, check=True)
        download_extract_github_asset("https://github.com/FuturFusion/migration-manager/releases/download/" + version + "/migration-manager-worker.img.gz", directory)
        subprocess.run(["mv", "migration-manager-worker.img", "worker-x86_64.img"], cwd=directory, check=True)

    # Symlink targets
    for link in applications[artifact].get("link_targets", []):
        subprocess.run(["rm", "-f", link[1]], cwd=directory, check=True)
        subprocess.run(["ln", "-s", *link], cwd=directory, check=True)

    # Generate the application's manifest
    create_application_manifest(artifact, version)

    # Rename any files or directories after everything is done
    for rename in applications[artifact].get("rename_targets", []):
        subprocess.run(["rm", "-rf", rename[1]], cwd=directory, check=True)
        subprocess.run(["mv", rename[0], rename[1]], cwd=directory, check=True)

def create_application_manifest(artifact, version):
    directory = applications[artifact].get("directory", artifact)

    # If building from main, set the version to be the current commit
    if version == "main":
        version = subprocess.run(["git", "rev-parse", "HEAD"], cwd=directory, capture_output=True, check=True).stdout.strip().decode("utf-8")

        # Check if a tag points to this commit, and if so, prefer that over the commit
        tags = subprocess.run(["git", "tag", "--points-at", version], cwd=directory, capture_output=True, check=True).stdout.strip().decode("utf-8").split("\n")
        if len(tags) > 0 and tags[0] != "":
            version = tags[0]

    manifest = {
        "name": artifact,
        "version": version,
        "repo": applications[artifact]["repo"],
        "installed_artifacts": [],
    }

    for target in applications[artifact]["install_targets"]:
        # Expand any glob pattern (fall back to the literal name for targets only created after this point)
        matches = sorted(glob.glob(os.path.join(directory, target[0]))) or [target[0]]

        for match in matches:
            manifest["installed_artifacts"].append(os.path.join("/", target[1], os.path.basename(match)))

    if os.path.exists("go.mod"):
        manifest["go_compiler"] = subprocess.run(["go", "version"], capture_output=True, check=True).stdout.strip().decode("utf-8")
        manifest["go_packages"] = []

        direct_deps = subprocess.run(["go", "list", "-mod=mod", "-m", "-f", "{{if not (or .Indirect .Main)}}{{.Path}} {{.Version}}{{end}}", "all"], cwd=directory, capture_output=True, check=True).stdout.strip().decode("utf-8")
        for line in direct_deps.split("\n"):
            parts = line.split(" ")
            manifest["go_packages"].append({
                "type": "go",
                "name": parts[0],
                "version": parts[1],
                "direct": True
            })

        indirect_deps = subprocess.run(["go", "list", "-mod=mod", "-m", "-f", "{{if .Indirect}}{{.Path}} {{.Version}}{{end}}", "all"], cwd=directory, capture_output=True, check=True).stdout.strip().decode("utf-8")
        for line in indirect_deps.split("\n"):
            parts = line.split(" ")
            manifest["go_packages"].append({
                "type": "go",
                "name": parts[0],
                "version": parts[1],
                "direct": False
            })

    with open(artifact+".json", "w") as f:
        json.dump(manifest, f)

def install(image, artifact):
    base_path = "../mkosi.images/"+image+"/mkosi.extra"
    directory = applications[artifact].get("directory", artifact)

    for target in applications[artifact]["clean_targets"]:
        # Clean any previously installed files
        for path in sorted(glob.glob(os.path.join(base_path, target))):
            subprocess.run(["rm", "-rf", path], check=True)

    for target in applications[artifact]["install_targets"]:
        # Expand any glob pattern in the source path
        sources = sorted(glob.glob(os.path.join(directory, target[0])))
        if len(sources) == 0:
            raise Exception("No match for install target " + target[0])

        for source in sources:
            # Some binaries may only be redistributed unmodified
            if os.path.isfile(source) and applications[artifact].get("strip", True):
                # Strip the binary (skip non-ELF files like firmware blobs)
                with open(source, "rb") as fd:
                    if fd.read(4) == b"\x7fELF":
                        subprocess.run(["strip", source], check=True)

        # Copy the targets into the mkosi image filesystem
        subprocess.run(["mkdir", "-p", os.path.join(base_path, target[1])], check=True)
        subprocess.run(["cp", "-r", *sources, os.path.join(base_path, target[1])], check=True)

    # Create the shared library symlinks as they can't be created on the read-only image
    for target in applications[artifact].get("ldconfig", []):
        target = target.replace("@MACHINE@", MACHINE)
        subprocess.run(["/sbin/ldconfig", "-n", os.path.join(base_path, target)], check=True)

    for link, target in applications[artifact].get("symlinks", []):
        link_path = os.path.join(base_path, link.replace("@MACHINE@", MACHINE))
        os.makedirs(os.path.dirname(link_path), exist_ok=True)
        subprocess.run(["ln", "-sfn", target, link_path], check=True)

    if artifact.startswith("linux-firmware"):
        with open(os.path.join(directory, "WHENCE"), "r") as f:
            for line in f:
                if not line.startswith("Link:"):
                    continue

                link, target = line.removeprefix("Link:").split("->", 1)
                link_path = os.path.join(base_path, "usr/lib/firmware", link.strip())
                if not os.path.exists(os.path.join(os.path.dirname(link_path), target.strip())):
                    continue

                subprocess.run(["ln", "-sf", target.strip(), link_path], check=True)

    # Conditionally install the Migration Manager worker image if performing an x86_64 build
    if artifact == "migration-manager" and ARCH == "amd64":
        subprocess.run(["mkdir", "-p", os.path.join(base_path, "usr/share/migration-manager/images/")], check=True)
        subprocess.run(["cp", "migration-manager/worker-x86_64.img", os.path.join(base_path, "usr/share/migration-manager/images/")], check=True)

    # Embed the linux-firmware-gpu version so it can be reported when the application is installed
    if artifact == "linux-firmware-gpu":
        with open(os.path.join(base_path, "usr/lib/firmware/linux-firmware-gpu-version"), "w") as f:
            f.write(applications[artifact]["version"])

def install_licenses(image, artifact):
    directory = applications[artifact].get("directory", artifact)

    # Default to the usual top-level license files
    paths = []
    for pattern in applications[artifact].get("license_files", ["COPYING*", "LICEN[CS]E*", "NOTICE*"]):
        matches = sorted(path for path in glob.glob(os.path.join(directory, pattern)) if os.path.isfile(path))
        if len(matches) == 0 and "license_files" in applications[artifact]:
            raise Exception("No match for license file " + pattern)

        paths += matches

    if len(paths) == 0:
        raise Exception("No license file found for " + artifact)

    # Combine everything into a single file to be picked up when generating the image's license information
    os.makedirs(os.path.join("licenses", image), exist_ok=True)
    with open(os.path.join("licenses", image, artifact), "w") as out:
        for path in paths:
            if len(paths) > 1:
                out.write("==> " + os.path.basename(path) + " <==\n")

            with open(path, "r", errors="replace") as f:
                out.write(f.read().rstrip("\n") + "\n")

            if len(paths) > 1 and path != paths[-1]:
                out.write("\n")

def create_image_manifest(image, applications):
    manifest = []

    for app in applications:
        with open(app+".json", "r") as f:
            manifest.append(json.load(f))

    with open(image+".json", "w") as f:
        json.dump(manifest, f)

def download_extract_nvidia_driver(artifact, directory, version):
    if artifact != NVIDIA_DRIVER:
        raise Exception("Only the NVIDIA driver can be built from a self-extracting installer")

    url = "https://developer.download.nvidia.com/compute/nvidia-driver/%s/local_installers/NVIDIA-Linux-%s-%s.run" % (version, MACHINE, version)

    # Skip the download if the right version is already extracted
    version_file = os.path.join(directory, ".app-build-version")
    if os.path.exists(version_file):
        with open(version_file, "r") as f:
            if f.read() == version:
                return

    subprocess.run(["rm", "-rf", directory, directory + ".run"], check=True)

    with requests.get(url, stream=True) as req:
        req.raise_for_status()
        with open(directory + ".run", "wb") as f:
            for chunk in req.iter_content(chunk_size=16*1024*1024):
                f.write(chunk)

    subprocess.run(["sh", directory + ".run", "--extract-only", "--target", directory], check=True)
    subprocess.run(["rm", "-f", directory + ".run"], check=True)

    with open(version_file, "w") as f:
        f.write(version)

def download_extract_github_asset(asset_url, directory):
    req = requests.get(asset_url, stream=True)
    if asset_url.endswith(".tar.gz"):
        tf = tarfile.open(fileobj=req.raw, mode="r|gz")
        tf.extractall(path=directory)
    elif asset_url.endswith(".gz"):
        with gzip.open(req.raw) as gz:
            with open(os.path.join(directory, os.path.basename(asset_url).removesuffix(".gz")), "wb") as f:
                while True:
                    chunk = gz.read(100*1024*1024)
                    if not chunk:
                        break

                    f.write(chunk)
    else:
        raise Exception("Unsupported asset: " + asset_url)


if __name__ == "__main__":
    for app in applications:
        skip = False
        for requirement in applications[app].get("requires", []):
            if not os.path.exists(requirement):
                print("Skipping " + app + " due to missing requirement")
                skip = True
                break
        if skip:
            continue

        if app == "incus-osd":
            # incus-osd is already built, so we only need to generate its manifest
            create_application_manifest("incus-osd", "main")
        else:
            print("Building " + app)
            build(app)

    shutil.rmtree("licenses", ignore_errors=True)

    for image, apps in images:
        for app in apps:
            print("Installing " + app + " for image " + image)
            install(image, app)
            install_licenses(image, app)

        print("Creating manifest for " + image)
        create_image_manifest(image, apps)
