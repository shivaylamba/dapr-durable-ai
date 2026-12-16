import json

from agent import llm
from agent.llm import LocalChatClient
from agent.runs import cited
from agent.workflow import build_task, parse_plan

TOOLS = [{"type": "function", "function": {"name": "search_knowledge"}}]


def _tool_message(results):
    return {"role": "tool", "name": "search_knowledge", "tool_call_id": "c1", "content": json.dumps({"results": results})}


def test_first_turn_asks_for_a_search_on_the_question_only():
    task = build_task("Where does the scheduler keep reminders?", ["scheduler reminders storage"], [])
    reply = LocalChatClient().generate(messages=[{"role": "user", "content": task}], tools=TOOLS).get_message()
    assert reply.content is None
    call = reply.tool_calls[0]
    assert call.function.name == "search_knowledge"
    assert json.loads(call.function.arguments) == {"query": "Where does the scheduler keep reminders?"}


def test_answer_quotes_the_best_sentence_and_cites_it():
    task = build_task("Where does the scheduler keep reminders?", ["x"], [])
    messages = [
        {"role": "user", "content": task},
        {"role": "assistant", "content": None, "tool_calls": [{"id": "c1"}]},
        _tool_message([
            {"n": 1, "source": "a.md", "text": "Bananas are rich in potassium. They grow in bunches."},
            {"n": 2, "source": "a.md", "text": "The Scheduler service keeps reminders in an embedded etcd database. It runs three replicas."},
        ]),
    ]
    text = llm.text_of(LocalChatClient().generate(messages=messages, tools=TOOLS))
    assert "embedded etcd database" in text and "[2]" in text
    assert "Bananas" not in text


def test_no_relevant_passage_means_an_honest_no_answer():
    task = build_task("What is the refund policy?", ["x"], [])
    messages = [{"role": "user", "content": task}, _tool_message([{"n": 1, "source": "a.md", "text": "Bananas grow in bunches on tall plants."}])]
    assert llm.text_of(LocalChatClient().generate(messages=messages, tools=TOOLS)) == llm.NOTHING_FOUND
    empty = [{"role": "user", "content": task}, _tool_message([])]
    assert llm.text_of(LocalChatClient().generate(messages=empty, tools=TOOLS)) == llm.NOTHING_FOUND


def test_plan_request_and_plan_parsing():
    reply = LocalChatClient().generate(messages=[{"role": "user", "content": f"{llm.PLAN_OPEN}how do timers work?{llm.PLAN_CLOSE}"}])
    assert parse_plan(llm.text_of(reply), "fallback") == ["how do timers work?"]
    assert parse_plan('Sure! ["a", " b ", 3, ""]', "q") == ["a", "b"]
    assert parse_plan("not json at all", "q") == ["q"]
    assert parse_plan("[]", "q") == ["q"]
    assert len(parse_plan(json.dumps([str(i) for i in range(9)]), "q")) == 4


def test_only_cited_evidence_becomes_a_citation():
    evidence = [{"n": 1, "chunk_id": "a"}, {"n": 2, "chunk_id": "b"}, {"n": 3, "chunk_id": "c"}]
    assert [e["n"] for e in cited("Timers are durable [3]. So are retries [1][3].", evidence)] == [1, 3]
    assert cited("No citations here, and [99] does not exist.", evidence) == []


def test_task_includes_history_and_plan():
    task = build_task("And the retries?", ["retry policy"], [{"question": "How do timers work?", "answer": "Durably."}])
    assert "How do timers work?" in task and "- retry policy" in task and "<question>And the retries?</question>" in task
