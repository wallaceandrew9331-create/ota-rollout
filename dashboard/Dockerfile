FROM node:24-alpine AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY . .
RUN npm run build

FROM nginx:1.27-alpine
ENV API_UPSTREAM=controller:8080
COPY nginx/default.conf.template /etc/nginx/templates/default.conf.template
COPY --chmod=755 nginx/05-resolver.sh /docker-entrypoint.d/05-resolver.sh
COPY --from=build /app/dist /usr/share/nginx/html
EXPOSE 8080
