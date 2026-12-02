package actions

// Runtime image selections are operator-maintained here. Tenants select only a
// runtime and supported version, never an image or a command line.
const (
	siteNginxImage = "nginxinc/nginx-unprivileged:1.28-alpine"
	siteNodeImage  = "node:22-alpine"
)

var sitePHPImages = map[string]string{
	"8.2": "php:8.2-fpm-alpine",
	"8.3": "php:8.3-fpm-alpine",
	"8.4": "php:8.4-fpm-alpine",
}

const siteNginxConfig = `
worker_processes 1;
pid /tmp/nginx.pid;
error_log /dev/stderr warn;
events { worker_connections 512; }
http {
    include /etc/nginx/mime.types;
    default_type application/octet-stream;
    access_log /dev/stdout;
    client_body_temp_path /tmp/client_body;
    fastcgi_temp_path /tmp/fastcgi;
    proxy_temp_path /tmp/proxy;
    uwsgi_temp_path /tmp/uwsgi;
    scgi_temp_path /tmp/scgi;
    server_tokens off;%s
    server {
        listen 8080;
        root /srv/site;
        index %s;%s
        disable_symlinks on;
        location ~ (^|/)\. { return 404; }
        location / { try_files $uri $uri/ %s; }
        %s
    }
}
`

const siteStaticHandler = `location ~* \.ph(?:p[0-9]*|ar|tml|ps)(?:$|/) { return 404; }`

const wordpressNginxRules = `
        location = /wp-config.php { return 404; }
        location ^~ /wp-content/uploads/ {
            location ~ (^|/)\. { return 404; }
            location ~* \.ph(?:p[0-9]*|ar|tml|ps)(?:$|/) { return 404; }
            try_files $uri =404;
        }
`

const sitePHPHandler = `
        location ~* \.php$ {
            client_max_body_size %dm;
            fastcgi_read_timeout %ds;
            try_files $uri =404;
            include /etc/nginx/fastcgi_params;
            fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;
            fastcgi_param HTTP_PROXY "";
            fastcgi_pass unix:/run/hostkit-fpm/site.sock;
        }
        location ~* \.(?:phar|phtml|phps|php[0-9]+)(?:$|/) { return 404; }
`

const siteFPMConfig = `
[global]
error_log = /proc/self/fd/2
[site]
listen = /run/hostkit-fpm/site.sock
listen.mode = 0600
pm = ondemand
pm.max_children = %d
pm.process_idle_timeout = 10s
pm.max_requests = %d
catch_workers_output = yes
decorate_workers_output = no
clear_env = yes
security.limit_extensions = .php
request_terminate_timeout = %ds
`

const sitePHPIni = `
expose_php = Off
user_ini.filename =
log_errors = On
error_log = /proc/self/fd/2
upload_tmp_dir = /tmp
session.save_path = /tmp
cgi.fix_pathinfo = 0
disable_functions = exec,passthru,shell_exec,system,proc_open,popen,pcntl_exec,dl,putenv
`

// npm and its lifecycle scripts run inside the confined tenant container.
// The published source remains read-only and dependencies live in tmpfs.
const siteNodeBootstrap = `
const { cpSync, rmSync, readFileSync } = require("node:fs");
const { spawn } = require("node:child_process");
const app = "/app/source";
function npm(args, next) {
    const child = spawn("npm", args, { cwd: app, stdio: "inherit" });
    const stop = signal => child.kill(signal);
    const term = () => stop("SIGTERM");
    const interrupt = () => stop("SIGINT");
    process.once("SIGTERM", term);
    process.once("SIGINT", interrupt);
    child.once("error", error => { console.error(error.message); process.exit(1); });
    child.once("close", (code, signal) => {
        process.removeListener("SIGTERM", term);
        process.removeListener("SIGINT", interrupt);
        if (code === 0 && !signal && next) next();
        else process.exit(code ?? 1);
    });
}
function start() {
    rmSync(app, { recursive: true, force: true });
    cpSync("/srv/site", app, { recursive: true, verbatimSymlinks: true });
    npm(["ci", "--omit=dev", "--no-audit", "--no-fund"], () => npm(["start"]));
}
if (process.argv[2]) {
    const redirects = new Map(JSON.parse(readFileSync(process.argv[2], "utf8")).map(
        rule => [rule.host + ":" + rule.from, rule]
    ));
    require("node:http").createServer((req, res) => {
        const host = (req.headers.host || "").split(":")[0].toLowerCase().replace(/\.$/, "");
        const path = req.url.split("?")[0];
        const rule = redirects.get(host + ":" + path);
        if (rule) res.writeHead(rule.code, { Location: rule.to });
        else res.writeHead(404);
        res.end();
    }).listen(8081, "0.0.0.0", start);
} else {
    start();
}
`

const siteNodeHealth = `const socket = require("node:net").connect(8080, "127.0.0.1"); socket.once("connect", () => socket.end()); socket.once("error", () => process.exit(1));`
