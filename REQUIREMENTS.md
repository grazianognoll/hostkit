Context: This should be a hosting panel written in golang (for the backend) and node.js (for the frontend).


How the underlying stack works:

in the /srv/traefik/compose.yml:
```
services:
  traefik:
    image: traefik:v3.6
    container_name: traefik
    restart: unless-stopped
    security_opt:
      - no-new-privileges:true
    ports:
      - "80:80"
      - "443:443"
    networks:
      - proxy
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
      - ./letsencrypt:/letsencrypt
    command:
      - --api.dashboard=true
      - --log.level=INFO

      - --entrypoints.web.address=:80
      - --entrypoints.websecure.address=:443

      - --providers.docker=true
      - --providers.docker.exposedbydefault=false

      - --certificatesresolvers.le.acme.email=postmaster@gnoll.ovh
      - --certificatesresolvers.le.acme.storage=/letsencrypt/acme.json
      - --certificatesresolvers.le.acme.httpchallenge=true
      - --certificatesresolvers.le.acme.httpchallenge.entrypoint=web

    labels:
      - traefik.enable=true

      # Optional: expose Traefik dashboard behind auth
      # If you don’t want it, delete this whole labels block.
      - traefik.http.routers.traefik.rule=Host(`traefik.gnoll.ovh`)
      - traefik.http.routers.traefik.entrypoints=websecure
      - traefik.http.routers.traefik.tls.certresolver=le
      - traefik.http.routers.traefik.service=api@internal
      - traefik.http.middlewares.traefik-auth.basicauth.users=gnoll:$$apr1$$zZEnlq8z$$mXJiuUXCbvPmyGV1wPXCv/
      - traefik.http.routers.traefik.middlewares=traefik-auth

networks:
  proxy:
    external: true
```

in the /srv/clients/$CLIENTNAME/ each client has the following configuration:
compose.yml:
```
services:
  web:
    image: nginx:1.27-alpine
    restart: unless-stopped
    depends_on:
      - php
    networks:
      - proxy
      - internal
    volumes:
      - ./public/www:/var/www/html
      - ./nginx/default.conf:/etc/nginx/conf.d/default.conf:ro
    labels:
      - traefik.enable=true
      - traefik.docker.network=proxy

      - traefik.http.routers.client1.rule=Host(`skyline.gnoll.ovh`)
      - traefik.http.routers.client1.entrypoints=websecure
      - traefik.http.routers.client1.tls.certresolver=le

      - traefik.http.services.client1.loadbalancer.server.port=80

  php:
    image: php:8.3-fpm-alpine
    restart: unless-stopped
    networks:
      - internal
    volumes:
      - ./public/www:/var/www/html
    environment:
      PHP_MEMORY_LIMIT: 256M
      PHP_UPLOAD_MAX_FILESIZE: 64M
      PHP_POST_MAX_SIZE: 64M
    # For WordPress you typically need extensions.
    # See the “PHP extensions for WordPress” section below.

#  db:
#    image: mariadb:11.4
#    restart: unless-stopped
#    networks:
#      - internal
#    environment:
#      MARIADB_ROOT_PASSWORD: change_this_root_password
#      MARIADB_DATABASE: client1db
#      MARIADB_USER: client1user
#      MARIADB_PASSWORD: change_this_db_password
#    volumes:
#      - ./db:/var/lib/mysql

networks:
  proxy:
    external: true
  internal:
    internal: true
```

nginx/default.conf:
```
server {
  listen 80;
  server_name _;

  root /var/www/html;
  index index.php index.html;

  client_max_body_size 64m;

  location / {
    try_files $uri $uri/ /index.php?$args;
  }

  location ~ \.php$ {
    include fastcgi_params;
    fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;
    fastcgi_pass php:9000;
  }

  location ~* \.(jpg|jpeg|png|gif|ico|css|js|svg|woff2?)$ {
    expires 30d;
    add_header Cache-Control "public, max-age=2592000";
    try_files $uri =404;
  }
}
```
public/www contains the web files of the client
public/.ssh/authorized_keys contains the authorized keys for the client


There is a separate ssh configuration in /etc/ssh/sshd_config_sftp :

```
Port 2222
ListenAddress 0.0.0.0

HostKey /etc/ssh/ssh_host_ed25519_key
HostKey /etc/ssh/ssh_host_rsa_key

PidFile /run/sshd_sftp.pid

PermitRootLogin no
PasswordAuthentication yes
PubkeyAuthentication yes
KbdInteractiveAuthentication no
ChallengeResponseAuthentication no
UsePAM yes

AllowTcpForwarding no
X11Forwarding no
PermitTunnel no
AllowAgentForwarding no

Subsystem sftp internal-sftp

AllowGroups sftpusers

Match Group sftpusers
    ChrootDirectory /srv/clients/%u
    ForceCommand internal-sftp -d /public/www
    PasswordAuthentication yes
    PubkeyAuthentication yes
    AuthorizedKeysFile /srv/clients/%u/public/.ssh/authorized_keys
```

each client has a sftp user in the sftpusers group.



I want to create a panel to:
1) Allow clients to login into their panel with a password with the options to add a passkey or OTP (i.e. google authenticator)
2) Allow them to reset their "sftp user" password and ideally allow them to select if they want to allow password authentication.
3) Allow them to add/remove ssh keys for their user.
4) Allow them to add or remove domains from their plan (this should modify the docker compose)
5) Allow them to set email forwarding for their domains

It should also provide access for me and allow me to:
1) Add new client accounts, this should automatically set up a new folder, account, docker compose stack
2) Enable features for clients (resource limits like cpu, ram and storage. MySQL, PHP, Node.js etc), email forwarding, etc.
