# Deployment development status

HostKit currently supports deploying site content uploaded through SFTP. See [Websites](WEBSITES.md) for the supported workflow. The release-based deployment pipeline is pending, including the deployment API, Git builds, credential and webhook management, release activation and rollback, and the panel UI.

The agent contains an internal ZIP and tar.gz staging component for future artifact uploads. It extracts into a fresh private directory under a caller-controlled parent, rejects links and special files, and uses fixed permissions. The caller supplies compressed size, decoded size, entry count, and expansion limits. Implicit directories count toward the filesystem entry limit. For tar.gz the decoded limit includes archive metadata and padding. ZIP uses a separate 16 MiB central directory limit and accepts single-disk ZIP32 archives. Failed extraction attempts remove the staging directory.

The staging component has no HTTP or agent action entry point. It requires a private, immutable input file for the duration of extraction. Upload handling, tenant ownership assignment, release publication, and backup integration still need implementation. There is no Git clone or build execution path in either systemd or container host mode.
