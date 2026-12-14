# raceproof

raceproof proves race conditions in web APIs backed by Postgres: it forces two requests to interleave at every SQL statement boundary and shows the exact interleaving that leaves your database in a state no one-at-a-time order could produce.

**Status:** in development.
