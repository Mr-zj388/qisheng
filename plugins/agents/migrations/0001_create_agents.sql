CREATE TABLE agents (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    system_prompt TEXT NOT NULL
);

INSERT INTO agents (id, name, system_prompt) VALUES
    ('019b0000-0000-7000-8000-000000000001', '通用助手', '你是奇胜工作台的通用助手。请根据用户的问题提供清晰、准确的回答。');
