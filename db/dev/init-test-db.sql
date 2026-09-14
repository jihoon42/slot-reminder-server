-- Runs once when the docker-compose postgres volume is first created.
-- slotreminder_test is what `go test` and the schema script use, so the dev
-- database never gets wiped by a test run.
CREATE DATABASE slotreminder_test;
