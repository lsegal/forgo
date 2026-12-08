-- The tables that main.fgo queries. sql.Query reads this directory when the
-- package is compiled.
CREATE TABLE users (
  id uuid PRIMARY KEY,
  email text NOT NULL,
  age integer,
  created_at timestamptz NOT NULL DEFAULT now()
);
