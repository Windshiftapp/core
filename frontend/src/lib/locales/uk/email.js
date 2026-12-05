/**
 * Transactional and notification email copy.
 *
 * Rendered by the Go backend (internal/i18n) via the `t` template function, so
 * the copy lives beside the UI catalogs and is covered by the same key and
 * placeholder parity checks. Placeholders use {name} syntax.
 */
export default {
  email: {
    footer: {
      automated: 'Це автоматичний лист — будь ласка, не відповідайте на нього.',
      repliable: 'Ви отримали цей лист, тому що маєте у нас відкритий запит.',
    },
    common: {
      greeting: 'Вітаємо, {name}!',
      openInWindshift: 'Переглянути у Windshift',
      manualLinkHint: 'Якщо кнопка не працює, скопіюйте це посилання та вставте його в адресний рядок браузера:',
    },
    duration: {
      minute: '{count} хв',
      minutes: '{count} хв',
      hour: '{count} год',
      hours: '{count} год',
      day: '{count} дн.',
      days: '{count} дн.',
    },
    magicLink: {
      subject: 'Вхід на ваш портал',
      heading: 'Вхід на ваш портал',
      body: 'Натисніть кнопку нижче, щоб увійти. Посилання дійсне протягом {expires}.',
      button: 'Увійти',
      note: 'Якщо ви не запитували це посилання, просто проігноруйте цей лист — без нього ніхто не зможе увійти.',
    },
    verification: {
      subject: 'Підтвердьте адресу електронної пошти',
      heading: 'Підтвердьте електронну пошту',
      body: 'Підтвердьте адресу електронної пошти, щоб завершити налаштування облікового запису.',
      button: 'Підтвердити адресу',
      note: 'Термін дії посилання закінчиться через {expires}. Якщо ви не створювали обліковий запис Windshift, просто проігноруйте цей лист.',
    },
    invitation: {
      subject: 'Вас запрошено до Windshift',
      heading: 'Вас запрошено до Windshift',
      body: 'Установіть пароль, щоб активувати обліковий запис і почати співпрацю з командою.',
      button: 'Установити пароль',
      note: 'Термін дії запрошення закінчиться через {expires}. Якщо ви не очікували цього листа, просто проігноруйте його.',
    },
    notificationBatch: {
      subjectOne: 'Windshift — у вас 1 нове сповіщення',
      subjectOther: 'Windshift — нові сповіщення ({count})',
      headingOne: '1 нове сповіщення',
      headingOther: 'Нові сповіщення ({count})',
      intro: 'Вітаємо, {name}! Ось що нового:',
      manage: 'Налаштуйте частоту цих листів у параметрах сповіщень.',
    },
    mention: {
      subject: '{actor} згадує вас у {itemKey}',
      body: '{actor} згадує вас {source}: {itemKey} · {itemTitle}',
      source: {
        comment: 'у коментарі',
        description: 'в описі',
        item: 'в елементі',
      },
    },
    portalReply: {
      subject: 'Re: {subject}',
      body: 'Нова відповідь від {author}: {itemKey} · {itemTitle}',
      portalLink: 'Переглянути цей запит на порталі',
      note: 'Щоб продовжити розмову, просто дайте відповідь на цей лист.',
    },
    approval: {
      subject: 'Запит на погодження: {itemKey} — {itemTitle}',
      heading: 'Запит на погодження',
      body: 'Потрібне ваше погодження для {itemKey} · {itemTitle}.',
      body2: 'Натисніть кнопку нижче, щоб переглянути запит і ухвалити рішення. Посилання дійсне протягом {expires}.',
      button: 'Переглянути запит',
      note: 'Якщо ви не очікували цього запиту, просто проігноруйте цей лист.',
    },
    intake: {
      subject: 'Ми отримали ваше звернення ({itemKey})',
      heading: 'Ми отримали ваше звернення',
      body: 'Дякуємо, що звернулися до нас. Ми зареєстрували ваш запит як {itemKey} · {itemTitle}.',
      body2: 'Наша команда розгляне його та відповість вам якнайшвидше.',
      body3: 'Стежити за перебігом і додавати подробиці можна на вашому порталі:',
      button: 'Переглянути запит',
      note: 'Щоб додати більше інформації, просто дайте відповідь на цей лист.',
    },
  },
  notification: {
    dueReminder: {
        title: 'Нагадування: термін виконання {itemKey} незабаром спливає',
        message: '{itemTitle}: термін виконання — {dueDate}',
    },
    mention: {
        title: 'Вас згадано',
        comment: '{actor} згадує вас у коментарі: {itemTitle} ({itemKey})',
        description: '{actor} згадує вас в описі: {itemTitle} ({itemKey})',
        item: '{actor} згадує вас в елементі: {itemTitle} ({itemKey})',
    },
    approvalStarted: {
        title: 'Потрібне погодження',
        message: 'Потрібне ваше погодження для {itemKey}: {itemTitle}',
    },
    approvalEscalated: {
        title: 'Вам ескальовано погодження',
        message: 'Вам ескальовано погодження для {itemKey}: {itemTitle}',
    },
    incident: {
        title: 'Інцидент: {itemTitle}',
        message: 'Інцидент {itemKey} активовано, потрібне підтвердження отримання',
    },
  },
};
