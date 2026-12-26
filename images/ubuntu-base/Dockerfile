# What most labs run on: Ubuntu, plus what a student expects to find on a server.
FROM ubuntu:24.04
RUN apt-get update -q \
 && apt-get install -yq --no-install-recommends less nano vim-tiny file bash-completion \
 && rm -rf /var/lib/apt/lists/*
