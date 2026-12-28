-- Forgejo Actions: afgeronde runs ouder dan 7 dagen dagelijks weg (MySQL-event in database forgejo).
--
--   action_run ─┬─ action_run_job ── action_task ─┬─ action_task_step
--               │                                 └─ action_task_output
--               └─ (logbestanden: Forgejo zelf, LOG_RETENTION_DAYS=5 in docker-compose.yaml; eerder
--                   dan hier, want Forgejo vindt de logs via action_task: rij weg = log blijft liggen)
--
-- Waarom: Forgejo ruimt runs nooit op. Op 28-12-2026 stonden er 20.000 runs en 105.000 taken
-- (±1.200 runs per dag door de regie-tik); actions/tasks gaf alles terug en Forgejo werd traag.
-- Alleen afgeronde runs (status 1-4); wachtende, lopende en geblokkeerde runs blijven staan.
--
-- Toepassen (idempotent):
--   docker exec -i dockworks_mysql_8 sh -c 'mysql -uroot -p"$MYSQL_ROOT_PASSWORD" forgejo' \
--     < services/forgejo/15/opruimen-runs.sql

SET NAMES utf8mb4;
DROP EVENT IF EXISTS opruimen_actions_runs;

DELIMITER //
CREATE EVENT opruimen_actions_runs
  ON SCHEDULE EVERY 1 DAY STARTS (CURRENT_DATE + INTERVAL 1 DAY + INTERVAL 4 HOUR)
  DO BEGIN
    -- Forgejo-statussen: 1 success, 2 failure, 3 cancelled, 4 skipped, 5 waiting, 6 running, 7 blocked
    SET @grens = UNIX_TIMESTAMP(NOW() - INTERVAL 7 DAY);
    CREATE TEMPORARY TABLE IF NOT EXISTS oude_runs (id BIGINT PRIMARY KEY);
    TRUNCATE oude_runs;
    INSERT INTO oude_runs SELECT id FROM action_run WHERE status IN (1, 2, 3, 4) AND stopped > 0 AND stopped < @grens;
    DELETE s FROM action_task_step s JOIN action_task t ON t.id = s.task_id JOIN action_run_job j ON j.id = t.job_id
      JOIN oude_runs o ON o.id = j.run_id;
    DELETE x FROM action_task_output x JOIN action_task t ON t.id = x.task_id JOIN action_run_job j ON j.id = t.job_id
      JOIN oude_runs o ON o.id = j.run_id;
    DELETE t FROM action_task t JOIN action_run_job j ON j.id = t.job_id JOIN oude_runs o ON o.id = j.run_id;
    DELETE j FROM action_run_job j JOIN oude_runs o ON o.id = j.run_id;
    DELETE r FROM action_run r JOIN oude_runs o ON o.id = r.id;
    DROP TEMPORARY TABLE oude_runs;
  END //
DELIMITER ;
