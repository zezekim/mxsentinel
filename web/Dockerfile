# Builds the Next.js dashboard as a standalone server bundle.
#
# NEXT_PUBLIC_* values are baked at BUILD time. The browser talks to the API directly, so
# NEXT_PUBLIC_API_BASE must be the URL the browser can reach (the apid host port). Provide
# a token at build time too, or use `make web-dev` for local development.

FROM node:22-bookworm-slim AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .
ARG NEXT_PUBLIC_API_BASE=http://localhost:8080
ARG NEXT_PUBLIC_API_TOKEN=
# The build identity shown in the masthead and compared against /version to offer a
# reload after a deploy (see web/next.config.mjs). The build context is web/ alone, so
# there is no .git to read here — pass the commit in. Empty falls back to a timestamp,
# which still changes per build but says nothing about what is deployed.
ARG MXS_BUILD_ID=
ENV NEXT_PUBLIC_API_BASE=$NEXT_PUBLIC_API_BASE \
    NEXT_PUBLIC_API_TOKEN=$NEXT_PUBLIC_API_TOKEN \
    MXS_BUILD_ID=$MXS_BUILD_ID \
    NEXT_TELEMETRY_DISABLED=1
RUN npm run build

FROM node:22-bookworm-slim AS run
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 PORT=3000 HOSTNAME=0.0.0.0
COPY --from=build /app/.next/standalone ./
COPY --from=build /app/.next/static ./.next/static
COPY --from=build /app/public ./public
EXPOSE 3000
CMD ["node", "server.js"]
