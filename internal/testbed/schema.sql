CREATE TABLE gift_cards (
  code text PRIMARY KEY,
  balance_cents int NOT NULL CHECK (balance_cents >= 0)
);
CREATE TABLE orders (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  card_code text NOT NULL REFERENCES gift_cards (code),
  amount_cents int NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE users (
  id serial PRIMARY KEY,
  email text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE users_unique (
  id serial PRIMARY KEY,
  email text NOT NULL UNIQUE
);
INSERT INTO gift_cards VALUES ('GIFT50', 5000);
