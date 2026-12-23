FROM nginx:alpine

# The player library is part of the image: viewers then depend on this server
# only. The file name has the version, and index.html checks the content too.
RUN wget -qO /usr/share/nginx/html/hls-1.7.5.min.js https://cdn.jsdelivr.net/npm/hls.js@1.7.5/dist/hls.min.js && \
    echo "99a4302fc2142d36c221ab34a88a0804efe1f4670b4420da8e2a712f4f77d85a  /usr/share/nginx/html/hls-1.7.5.min.js" | sha256sum -c -

COPY nginx.conf /etc/nginx/nginx.conf
COPY realip.sh /docker-entrypoint.d/15-lcsm-realip.sh
RUN chmod +x /docker-entrypoint.d/15-lcsm-realip.sh && touch /etc/nginx/lcsm-realip.conf
COPY index.html /usr/share/nginx/html/

EXPOSE 80

CMD ["nginx", "-g", "daemon off;"]
