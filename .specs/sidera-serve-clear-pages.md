# Clear pages of the server

Status: proposed on 2026-12-31, built with it for a trial. An addition to [sidera-serve.md](sidera-serve.md).

## 1. Purpose

Whoever opens a voyage should see at once what it does, where, and how to start it. The pages of 0.27.0 make that hard:

- Nothing says in words what a course does. One has to know its file.
- "Only" is the limit of the hosts, "Who is told?" are the notifications, and "The course has nothing to choose" fills a section of its own.
- The texts chat where they should name things ("None that you may see", "Take back", "Give it up").

This is about words and order. The look of the pages is work of its own, for later.

## 2. The page of a voyage

From the top:

1. The name, and beside it *Simulate* and *Apply* if there is no parameter to choose.
2. A card with the summary, *Description* (folded), and the facts: project, course, fleet, hosts, effect, and the values that the voyage sets.
3. *Parameters*, only if there are any: the required ones, then the optional ones, folded. The buttons are below them.
4. Latest runs, schedules, notifications, and the actions on the voyage itself.

A viewer sees the same without parameters and buttons.

### Description

It is the docstring of the course: its first sentence is the summary, which the list of voyages shows below the name. If the voyage runs another function than `main`, the docstring of that function comes first, without its sections (`Args`, `Returns` and so on). There is no field to describe a voyage on the page: the text lives in Git with the course, and is approved with it.

A worker reads it together with the parameters. The page shows what was read last while a worker reads the course again, and the list asks for those that nobody has read yet. An approval has the courses of the project read again. `engine.Course` gets the fields `summary` and `doc`.

### Effect

One badge, by the strongest operation that the course may call: *Read-only*, *Makes changes*, *Runs actions*, *Unknown* or *No operations*. It opens the list of the operations, each with its effect and where it has it. A star marks those whose effect is only declared by the author of the course.

### Hosts

"All hosts that the course selects", or "Limited to" and the pattern.

## 3. Words

- A heading and a button name the thing or the action: *Notifications*, *Edit*, *Revoke*, *Abandon*, *Check for new commits*, *Run as*, *Requested by*.
- An empty list says so in two words: "No fleets."
- A hint says what a field takes, and is left out where the label is enough.
- What a dangerous button does is in its question, in full.
- The names of events, states, roles and paths stay as they are, as the API and the messages use them.

## 3a. Colours in scripts

The tab `command` of an operation colours its shell scripts and command lines: comments, strings, variables, keywords, and the first word of each command. The server cuts the text into pieces (`shell.go`), and the page prints each one as text, in a `span` with a class of the stylesheet. There is no library for it, in Go or in the browser: the pages come with no script of others but htmx. A script of another interpreter, by its first line, stays without colours, as do the answers of services.

The message of a request that got no answer says that it may have been carried out. The browser cannot know, and a run that is asked for twice runs twice.

## 4. Threats

- The description comes from the repository, which others may write to: it is shown as text only, with control characters made visible, as everything else from a course.
- Whoever may see a voyage sees the description and the operations of its course. They could already see its parameters and effects.
- A script may hold anything. Its pieces are the script, byte for byte, which a fuzz test checks; the page escapes them as before, and the script is read once from its start to its end, so that none takes long.
- The list has workers read courses. It asks once for each course that has not been read, and what a person waits for goes first.

## 5. Not here

- The description in the REST API: a program knows what it starts. It can be added without a break.
- Parameters that only sound like secrets. The server refuses a plain value for a parameter whose name has `secret` in it, also when it is a directory called `secrets`: the store does not know the course. The form no longer calls such a one a secret if its default is a plain text, but another plain text is still refused.

## 6. Tests

What a course says of itself in each way of writing it; the summaries, courses of older versions, courses that cannot be read and the order of the questions (store); the badge for each mix of effects; the page with none, only optional, and both kinds of parameters, and for a viewer (web); the pieces of a script (web); all pages in a browser with the Content-Security-Policy, with markup in the description.
