-- Runs once, when the volume is empty. The app gets its own database and an
-- account that is no superuser.
\getenv password POSTGRES_PASSWORD
CREATE ROLE brickstock LOGIN PASSWORD :'password';
CREATE DATABASE brickstock OWNER brickstock;
-- No superuser over the network, only inside of the container.
ALTER ROLE postgres PASSWORD NULL;
