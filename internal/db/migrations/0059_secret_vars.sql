-- A job's secret variables are now those survey_passwords names; the others
-- aren't decrypted. Jobs launched before are given the names they hold
-- encrypted, for those still to run or to be relaunched.
UPDATE unified_jobs SET survey_passwords = survey_passwords || (
    SELECT coalesce(jsonb_object_agg(m[1], '$encrypted$'), '{}')
    FROM regexp_matches(extra_vars, '"([^"\\]+)": ?"\$encrypted\$v1\$[^"]*"', 'g') m)
WHERE extra_vars LIKE '%$encrypted$v1$%';

-- Notification, schedule and node secrets were recorded encrypted.
UPDATE activity_stream SET changes = regexp_replace(changes::text, '\$encrypted\$v1\$[^"\\]*', '$encrypted$', 'g')::jsonb
WHERE changes::text LIKE '%$encrypted$v1$%';
UPDATE object_versions SET changes = regexp_replace(changes::text, '\$encrypted\$v1\$[^"\\]*', '$encrypted$', 'g')::jsonb
WHERE changes::text LIKE '%$encrypted$v1$%';
