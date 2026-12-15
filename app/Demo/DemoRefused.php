<?php

namespace App\Demo;

use Symfony\Component\HttpFoundation\Response;
use Symfony\Component\HttpKernel\Exception\HttpException;

/** Something tried to change data in demo mode. Answered like a locked route (Demo::refuse). */
class DemoRefused extends HttpException
{
    public function __construct()
    {
        parent::__construct(403, Demo::MESSAGE);
    }

    public function render(): Response
    {
        return Demo::refuse();
    }
}
