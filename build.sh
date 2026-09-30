#!/bin/sh

rm -f agentmate
go build -buildvcs=false -o agentmate ./cmd/agentmate
