-- Jobs stored their environment with the secrets their credentials inject.
-- The rules are jobs.RedactEnv's. A custom credential type can inject a secret
-- under any name, so what these types set is redacted whole.
WITH injected AS (
    SELECT DISTINCT jsonb_object_keys(injectors->'env') AS name
    FROM credential_types
    WHERE NOT managed AND jsonb_typeof(injectors->'env') = 'object'
)
UPDATE unified_jobs j SET job_env = (
    SELECT jsonb_object_agg(e.key, CASE
        WHEN e.key ~* 'PASS|SECRET|TOKEN' OR (e.key ~* 'KEY' AND e.key !~* '_KEY_FILE$')
            OR e.key IN (SELECT name FROM injected) THEN '"**********"'::jsonb
        WHEN jsonb_typeof(e.value) = 'string'
            THEN to_jsonb(regexp_replace(e.value #>> '{}', '(://[^/\s:@]*:)[^/\s@]+@', '\1**********@', 'g'))
        ELSE e.value END)
    FROM jsonb_each(j.job_env) e)
WHERE jsonb_typeof(job_env) = 'object' AND job_env <> '{}';
