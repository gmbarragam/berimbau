#!/bin/sh
# What the .deb and the .rpm say after they install. It runs as root, so it reads
# nothing and runs nothing: the person runs these as themselves.
echo "berimbau is installed. As yourself, not as root:"
echo "  berimbau service install         keep cards moving (Linux with systemd)"
echo "  berimbau init                    set up a project, inside its directory"
echo "  berimbau boards scan -i <dir>    find the projects under a directory"
