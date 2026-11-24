--
-- PostgreSQL database dump
--

SET statement_timeout = 0;
SET client_encoding = 'UTF8';

CREATE TABLE public.visits (
    id integer NOT NULL,
    path text NOT NULL,
    seen timestamp with time zone NOT NULL
);

COPY public.visits (id, path, seen) FROM stdin;
1	/	2026-01-01 10:00:00+00
2	/blog/	2026-01-01 10:05:00+00
\.

--
-- PostgreSQL database dump complete
--
