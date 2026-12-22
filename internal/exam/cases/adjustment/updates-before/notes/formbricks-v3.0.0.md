We're thrilled to announce the release of Formbricks 3.0, packed with powerful new features and improvements that make gathering insights and creating exceptional experiences easier than ever. 🎉🎉🎉

---

> [!IMPORTANT]    
> **Don't upgrade to 3.0 if you need SSO, user identification or cluster support on the community edition!**
With Formbricks 3.0, we're making some strategic changes to ensure long-term sustainability while keeping our core commitment to open source. While the Community Edition [got more powerful](https://formbricks.com/blog/formbricks-3-0), we're moving [some advanced features](https://formbricks.com/docs/self-hosting/license) to the Enterprise Edition.
If you upgrade to 3.0 and run the data migration, there IS NO WAY BACK to 2.7.2 - if you need to use SSO or one of the other previously free features, either stick with 2.7.x or [reach out](mailto:mail@example.com) for a custom quote.

---

# Major new features ✨
With our small team, we keep working hard to make Formbricks better for everyone: Our community as well as our Enterprise customers. Here are the highlights of Formbricks 3.0:

- **Multi-language support**: 🌍 Complete UI now available in English, French, German, and Portuguese. Need another language? [Get in touch 👋](mailto:mail@example.com)
- **Email Follow-ups**: 📧 Automatically send custom follow-up emails to your respondents, team mates or yourself
- **New "Contact" question type**: 📝 Capture and analyze contact information from your surveys.
- **AI Insights**: 🤖 Public beta for AI Insights generation for free text responses (BYO model on self-hosted)
- **Formbricks Wordpress Plugin**: 🔌 Embed surveys in your WordPress site with ease, [learn more here.](https://formbricks.com/blog/wordpress-surveys-plugin)
- **Teams and Access Rights**: 👥 Manage your team and access rights to specific surveys
- **Formbricks Cluster support & Helm Chart**: ⚓ Deploy Formbricks on Kubernetes
- **Advanced Logic**: 🧮 Add more complex logic to your surveys
- **Variables**: 🔢 Add text and numeric variables to keep track of scores, prices, etc.
- **Performance**: ⚡ Decrease for in-product survey server load by ~80%
- **Automatic Migrations**:✨ Makes upgrading to future versions of Formbricks a breeze.
- Better filters, templates, and tons of bug fixes.

Learn more in our [blog post](https://formbricks.com/blog/formbricks-3-0) for this release.

For details about the migration to 3.0.0 please visit our [migration guide](https://formbricks.com/docs/self-hosting/migration-guide).


---

## What's Changed
* feat: product model revamp in https://github.com/formbricks/formbricks/pull/4353
* feat: contacts revamp in https://github.com/formbricks/formbricks/pull/3399
* feat: new data migrations approach in https://github.com/formbricks/formbricks/pull/4466
* feat: survey follow ups in https://github.com/formbricks/formbricks/pull/4247
* feat: team users clean up in https://github.com/formbricks/formbricks/pull/4448
* feat: french translations in https://github.com/formbricks/formbricks/pull/4395
* feat: add multi arch to data-migration in https://github.com/formbricks/formbricks/pull/4421
* feat: add intercom in https://github.com/formbricks/formbricks/pull/4363
* feat: adds vercel style guide in surveys package WIP in https://github.com/formbricks/formbricks/pull/4401
* feat: allowed assigning of variable to open text number question in https://github.com/formbricks/formbricks/pull/4334
* feat: Auth module revamp in https://github.com/formbricks/formbricks/pull/4335
* feat: character limitations to free text question in https://github.com/formbricks/formbricks/pull/4047
* feat: created icon bar component in survey overview in https://github.com/formbricks/formbricks/pull/4240
* feat: logic fallback option added in https://github.com/formbricks/formbricks/pull/4306
* feat: updated org limits data migration in https://github.com/formbricks/formbricks/pull/4329
* feat: refactor remove branding in https://github.com/formbricks/formbricks/pull/4393
* fix: add time to exports in https://github.com/formbricks/formbricks/pull/4430
* fix: adds example CSV and other fixes on the contacts page in https://github.com/formbricks/formbricks/pull/4493
* fix: auto zoom on ios in https://github.com/formbricks/formbricks/pull/4502
* fix: broken invite flow in https://github.com/formbricks/formbricks/pull/4387
* fix: buggy docs navigation in https://github.com/formbricks/formbricks/pull/4441
* fix: build warnings in https://github.com/formbricks/formbricks/pull/4407
* fix: button descendant console error in https://github.com/formbricks/formbricks/pull/4468
* fix: created at to integrations in https://github.com/formbricks/formbricks/pull/4343
* fix: csp header in https://github.com/formbricks/formbricks/pull/4384
* fix: delete own account deletes org (#4419) in https://github.com/formbricks/formbricks/pull/4422
* fix: empty config projects in https://github.com/formbricks/formbricks/pull/4391
* fix: ending card url in https://github.com/formbricks/formbricks/pull/4364
* fix: error on modal opening in https://github.com/formbricks/formbricks/pull/4503
* fix: i18n issues in date picker in https://github.com/formbricks/formbricks/pull/4469
* fix: improved AI insights generation prompt in https://github.com/formbricks/formbricks/pull/4330
* fix: increase share rate limit in https://github.com/formbricks/formbricks/pull/4345
* fix: keyboard overlaps the survey in https://github.com/formbricks/formbricks/pull/4386
* fix: license cache issue in https://github.com/formbricks/formbricks/pull/4337
* fix: license checks in server actions in https://github.com/formbricks/formbricks/pull/4274
* fix: light mode in https://github.com/formbricks/formbricks/pull/4423
* fix: logic jump in https://github.com/formbricks/formbricks/pull/4501
* fix: migrations speed in https://github.com/formbricks/formbricks/pull/4492
* fix: missing impression count in https://github.com/formbricks/formbricks/pull/4397
* fix: name regex in https://github.com/formbricks/formbricks/pull/4328
* fix: next button label translation in https://github.com/formbricks/formbricks/pull/4398
* fix: next js 15 stale experimental flags in https://github.com/formbricks/formbricks/pull/4350
* fix: no displays for multi language surveys in https://github.com/formbricks/formbricks/pull/4482
* fix: onboarding invite in https://github.com/formbricks/formbricks/pull/4426
* fix: only one jump to question is allowed in https://github.com/formbricks/formbricks/pull/4332
* fix: ranking ques performance in https://github.com/formbricks/formbricks/pull/4301
* fix: react native sync in https://github.com/formbricks/formbricks/pull/4405
* fix: recall in slack integration in https://github.com/formbricks/formbricks/pull/4304
* fix: remove cache from identify endpoint to fix issues with recontact time in https://github.com/formbricks/formbricks/pull/4453
* fix: removes environment id in local storage in https://github.com/formbricks/formbricks/pull/4347
* fix: resolve BUG #4447 in https://github.com/formbricks/formbricks/pull/4458
* fix: response card tags not updating in https://github.com/formbricks/formbricks/pull/4424
* fix: search on contacts page in https://github.com/formbricks/formbricks/pull/4484
* fix: summary calculation in https://github.com/formbricks/formbricks/pull/4500
* fix: survey auto complete in https://github.com/formbricks/formbricks/pull/4442
* fix: survey release and close bug for first date of the month in https://github.com/formbricks/formbricks/pull/4311
* fix: survey saving with styles in https://github.com/formbricks/formbricks/pull/4404
* fix: sync endpoint cache in https://github.com/formbricks/formbricks/pull/4394
* fix: translations and onboarding bug in https://github.com/formbricks/formbricks/pull/4370
* fix: typo in pricing table in https://github.com/formbricks/formbricks/pull/4377
* fix: usability improvements survey editor in https://github.com/formbricks/formbricks/pull/4362
* fix: user(owner) delete bug in https://github.com/formbricks/formbricks/pull/4388
* fix: variable docs in https://github.com/formbricks/formbricks/pull/4338
* fix: vercel build in https://github.com/formbricks/formbricks/pull/4351
* fix: video embed url in https://github.com/formbricks/formbricks/pull/4485
* fix: webhook deleteion and updation working in https://github.com/formbricks/formbricks/pull/4431
* fix: welcome card description not updating in https://github.com/formbricks/formbricks/pull/4440
* fix: wrong invite message in https://github.com/formbricks/formbricks/pull/4470
* chore(deps): bump nanoid from 5.0.7 to 5.0.9 in the npm_and_yarn group across 1 directory in https://github.com/formbricks/formbricks/pull/4428
* chore: Billing to new module structure in https://github.com/formbricks/formbricks/pull/4308
* chore: Freeze client api + api docs in https://github.com/formbricks/formbricks/pull/4373
* chore: add github issue task template in https://github.com/formbricks/formbricks/pull/4340
* chore: added shadcn button in https://github.com/formbricks/formbricks/pull/4392
* chore: make redis an enterprise feature in https://github.com/formbricks/formbricks/pull/4314
* chore: move ee services to new module structure in https://github.com/formbricks/formbricks/pull/4317
* chore: move ui components to modules in https://github.com/formbricks/formbricks/pull/4342
* chore: moves survey follow ups to community in https://github.com/formbricks/formbricks/pull/4476
* chore: next and react version bump in https://github.com/formbricks/formbricks/pull/4459
* chore: next version upgrade in https://github.com/formbricks/formbricks/pull/4291
* chore: onboarding cleanup in https://github.com/formbricks/formbricks/pull/4479
* chore: preparations for 3.0 release in https://github.com/formbricks/formbricks/pull/4499
* chore: removed experience page in https://github.com/formbricks/formbricks/pull/4320
* chore: update all npm dependencies in https://github.com/formbricks/formbricks/pull/4486
* chore: update client api rate limits in https://github.com/formbricks/formbricks/pull/4425
* chore: update github issue template in https://github.com/formbricks/formbricks/pull/4339
* chore: upgrade node to 22, upgrade pnpm, upgrade turbo in https://github.com/formbricks/formbricks/pull/4374
* chore: upselling UI in https://github.com/formbricks/formbricks/pull/4491
* chore: vercel style guide (part 1) in https://github.com/formbricks/formbricks/pull/4451
* docs: Update license docs in https://github.com/formbricks/formbricks/pull/4488
* docs: management api endpoints for contacts in https://github.com/formbricks/formbricks/pull/4494
* docs: mention `ENCRYPTION_KEY` length limit in https://github.com/formbricks/formbricks/pull/4360
* docs: move community from Discord to Github Discussions in https://github.com/formbricks/formbricks/pull/4365
* docs: redis docs in https://github.com/formbricks/formbricks/pull/4316
* docs: update docs in https://github.com/formbricks/formbricks/pull/4449
