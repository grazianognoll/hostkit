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
