#!/bin/sh
set -eu
umask 077

if [ "$#" -ne 1 ]; then
    echo "Usage: $0 /absolute/path/to/new-tls-directory" >&2
    exit 2
fi
case "$1" in
    /*) ;;
    *) echo "Use an absolute output path" >&2; exit 2 ;;
esac

mkdir -- "$1"
cd -- "$1"
mkdir agent database

make_ca() {
    openssl req -new -x509 -newkey rsa:3072 -nodes -sha256 -days 1825 \
        -subj "/CN=HostKit $1 CA" -addext 'basicConstraints=critical,CA:TRUE,pathlen:0' \
        -addext 'keyUsage=critical,keyCertSign,cRLSign' -keyout "$1/ca.key" -out "$1/ca.crt"
}

issue() {
    directory=$1 name=$2 usage=$3 san=$4
    openssl req -new -newkey rsa:3072 -nodes -sha256 -subj "/CN=HostKit $name" \
        -keyout "$directory/$name.key" -out "$directory/$name.csr"
    {
        printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=%s\n' "$usage"
        if [ -n "$san" ]; then
            printf 'subjectAltName=%s\n' "$san"
        fi
    } > "$directory/extensions"
    openssl x509 -req -sha256 -days 365 -in "$directory/$name.csr" \
        -CA "$directory/ca.crt" -CAkey "$directory/ca.key" -CAcreateserial \
        -extfile "$directory/extensions" -out "$directory/$name.crt"
    rm -- "$directory/$name.csr" "$directory/extensions"
}

make_ca agent
issue agent server serverAuth 'IP:172.31.251.1,IP:127.0.0.1,DNS:localhost'
issue agent client clientAuth ''
make_ca database
issue database mysql serverAuth 'IP:172.31.250.3,DNS:mysql,DNS:mysql-admin'
issue database postgres serverAuth 'IP:172.30.0.3,DNS:customer-postgres'
chmod 0644 agent/*.crt database/*.crt
