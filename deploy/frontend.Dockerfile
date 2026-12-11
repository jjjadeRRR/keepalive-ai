# syntax=docker/dockerfile:1
FROM node:20-alpine AS builder

WORKDIR /app

# Relative URLs preserve the existing authenticated nginx/API routing.
ARG VITE_API_BASE_URL=
ENV VITE_API_BASE_URL=$VITE_API_BASE_URL

COPY web/package.json web/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm,sharing=locked \
    npm ci --no-audit --no-fund

# Do not copy host node_modules, prebuilt assets, .env files or credentials.
COPY web/tsconfig*.json web/vite.config.ts web/index.html ./
COPY web/src/ ./src/
COPY web/public/ ./public/
RUN npm run build

FROM nginx:alpine

COPY --from=builder /app/dist/ /usr/share/nginx/html/
COPY web/nginx.conf /etc/nginx/conf.d/default.conf

EXPOSE 80
CMD ["nginx", "-g", "daemon off;"]
