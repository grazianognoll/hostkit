ARG PHP_VERSION=8.4
FROM php:${PHP_VERSION}-fpm-alpine

# Keep extensions installed as shared modules. HostKit alone chooses which
# modules to load by generating the site's root-controlled php.ini.
RUN set -eux; \
    apk add --no-cache freetype libjpeg-turbo libpng libwebp icu-libs libzip imagemagick libpq libxml2; \
    apk add --no-cache --virtual .php-build $PHPIZE_DEPS freetype-dev libjpeg-turbo-dev libpng-dev libwebp-dev icu-dev libzip-dev imagemagick-dev postgresql-dev libxml2-dev; \
    docker-php-ext-configure gd --with-freetype --with-jpeg --with-webp; \
    docker-php-ext-install -j"$(getconf _NPROCESSORS_ONLN)" intl gd zip exif bcmath soap mysqli pdo_mysql pdo_pgsql opcache; \
    pecl install imagick-3.8.1 redis-6.2.0; \
    rm -f /usr/local/etc/php/conf.d/docker-php-ext-*.ini; \
    rm -rf /tmp/pear; \
    apk del .php-build

RUN set -eux; \
    apk add --no-cache --virtual .wp-cli-download curl; \
    curl --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --max-time 90 \
      https://github.com/wp-cli/wp-cli/releases/download/v2.12.0/wp-cli-2.12.0.phar \
      --output /usr/local/lib/wp-cli.phar; \
    printf '%s  %s\n' 'be928f6b8ca1e8dfb9d2f4b75a13aa4aee0896f8a9a0a1c45cd5d2c98605e6172e6d014dda2e27f88c98befc16c040cbb2bd1bfa121510ea5cdf5f6a30fe8832' /usr/local/lib/wp-cli.phar | sha512sum -c -; \
    chmod 0444 /usr/local/lib/wp-cli.phar; \
    apk del .wp-cli-download
