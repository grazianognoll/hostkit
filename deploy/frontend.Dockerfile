FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY frontend/package*.json ./
RUN npm ci
COPY frontend/app ./app
COPY frontend/components ./components
COPY frontend/hooks ./hooks
COPY frontend/lib ./lib
COPY frontend/styles ./styles
COPY frontend/next.config.mjs ./
ARG NEXT_PUBLIC_API_BASE
ARG HOSTKIT_API_UPSTREAM
ENV NEXT_PUBLIC_API_BASE=$NEXT_PUBLIC_API_BASE HOSTKIT_API_UPSTREAM=$HOSTKIT_API_UPSTREAM NEXT_TELEMETRY_DISABLED=1
RUN npm run build

FROM node:22-bookworm-slim
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1
COPY --from=build --chown=node:node /app /app
USER node
CMD ["npm", "start", "--", "--hostname", "0.0.0.0"]
